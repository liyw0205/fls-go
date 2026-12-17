//go:build linux || android

package prootruntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRuntimeArchiveRoundTripAndPublication(t *testing.T) {
	source := runtimeSourceFixture(t)
	architecture, _ := runtimeArchitecture()
	parent := t.TempDir()
	archive := filepath.Join(parent, "runtime.tar.gz")
	destination := filepath.Join(parent, "unpacked")
	longTarget := "/" + strings.Repeat("guest/", 30) + "file"
	if err := os.Symlink(longTarget, filepath.Join(source, "rootfs", "long-link")); err != nil {
		t.Fatal(err)
	}
	fileName := filepath.Join(source, "rootfs", "privileged")
	if err := os.WriteFile(filepath.Join(source, "rootfs", "package:arm64.list"), []byte("dpkg metadata"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileName, []byte("retained payload"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fileName, 0755|os.ModeSetuid|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(1700000000, 0)
	if err := os.Chtimes(fileName, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(source, "rootfs", "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(source, "rootfs", "tmp"), 0777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	packed, err := PackRuntime(context.Background(), source, archive, architecture)
	if err != nil || packed.State != "packed" || !validSHA256(packed.SHA256) {
		t.Fatal(packed, err)
	}
	unpacked, err := UnpackRuntime(context.Background(), archive, destination, architecture, packed.SHA256)
	if err != nil || unpacked.State != "unpacked" || unpacked.SHA256 != packed.SHA256 {
		t.Fatal(unpacked, err)
	}
	if err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, _ := filepath.Rel(source, path)
		a, err := os.Lstat(path)
		if err != nil {
			return err
		}
		b, err := os.Lstat(filepath.Join(destination, rel))
		if err != nil {
			return err
		}
		if b.Mode() != a.Mode() & ^(os.ModeSetuid|os.ModeSetgid) {
			t.Fatalf("mode mismatch for %s: %v vs %v", rel, a.Mode(), b.Mode())
		}
		if a.Mode()&os.ModeSymlink != 0 {
			original, _ := os.Readlink(path)
			extracted, _ := os.Readlink(filepath.Join(destination, rel))
			if original != extracted {
				t.Fatalf("symbolic link changed: %s", rel)
			}
		} else if a.Mode().IsRegular() {
			original, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			extracted, err := os.ReadFile(filepath.Join(destination, rel))
			if err != nil || !bytes.Equal(original, extracted) || b.ModTime().Unix() != a.ModTime().Unix() {
				t.Fatalf("file bytes or timestamp changed: %s: %v", rel, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, operation := range []func() error{
		func() error { _, err := PackRuntime(context.Background(), source, archive, architecture); return err },
		func() error {
			_, err := UnpackRuntime(context.Background(), archive, destination, architecture, packed.SHA256)
			return err
		},
		func() error {
			_, err := PackRuntime(context.Background(), source, filepath.Join(source, "self.tar.gz"), architecture)
			return err
		},
		func() error {
			_, err := UnpackRuntime(context.Background(), archive, filepath.Join(parent, "bad-hash"), architecture, strings.Repeat("0", 64))
			return err
		},
	} {
		if err := operation(); err == nil {
			t.Fatal("accepted replacement, overlap, or wrong digest")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := PackRuntime(ctx, source, filepath.Join(parent, "cancelled.tar.gz"), architecture); !errors.Is(err, context.Canceled) {
		t.Fatal("packing ignored cancellation", err)
	}
	if _, err := UnpackRuntime(ctx, archive, filepath.Join(parent, "cancelled"), architecture, packed.SHA256); !errors.Is(err, context.Canceled) {
		t.Fatal("unpacking ignored cancellation", err)
	}
	if stages, _ := filepath.Glob(filepath.Join(parent, ".runtime-*")); len(stages) != 0 {
		t.Fatal("failed archive operation left staging content", stages)
	}
}

func TestRuntimeArchiveRejectsUnsafeMembersAndDamagedStreams(t *testing.T) {
	architecture, _ := runtimeArchitecture()
	directory := func(name string) *tar.Header {
		return &tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0755, Format: tar.FormatPAX}
	}
	regular := func(name string) *tar.Header {
		return &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0644, Format: tar.FormatPAX}
	}
	link := func(name, target string) *tar.Header {
		return &tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: target, Mode: 0777, Format: tar.FormatPAX}
	}
	encode := func(headers []*tar.Header, tarTail bool) []byte {
		var content bytes.Buffer
		zipped := gzip.NewWriter(&content)
		writer := tar.NewWriter(zipped)
		for _, header := range headers {
			if err := writer.WriteHeader(header); err != nil {
				t.Fatal(err)
			}
		}
		// Oversized declarations are deliberately missing their body.
		if err := writer.Close(); err != nil && (len(headers) != 1 || headers[0].Size <= maxRuntimeFileSize) {
			t.Fatal(err)
		}
		if tarTail {
			if _, err := zipped.Write([]byte("hidden tar payload")); err != nil {
				t.Fatal(err)
			}
		}
		if err := zipped.Close(); err != nil {
			t.Fatal(err)
		}
		return content.Bytes()
	}
	pax := regular("manifest.json")
	pax.PAXRecords = map[string]string{"SCHILY.xattr.user.untrusted": "value"}
	oversized := regular("manifest.json")
	oversized.Size = maxRuntimeFileSize + 1
	empty := encode(nil, false)
	crc := bytes.Clone(empty)
	crc[len(crc)-8] ^= 1
	cases := []struct {
		name    string
		headers []*tar.Header
		data    []byte
		want    string
	}{
		{"traversal", []*tar.Header{regular("../outside")}, nil, "invalid runtime archive path"},
		{"absolute", []*tar.Header{regular("/outside")}, nil, "invalid runtime archive path"},
		{"backslash", []*tar.Header{regular(`rootfs\outside`)}, nil, "invalid runtime archive path"},
		{"unexpected-layout", []*tar.Header{regular("data-root")}, nil, "unexpected runtime archive layout"},
		{"duplicate", []*tar.Header{directory("rootfs"), regular("rootfs/file"), regular("rootfs/file")}, nil, "duplicate runtime entry"},
		{"linked-parent", []*tar.Header{directory("rootfs"), link("rootfs/jump", "/"), regular("rootfs/jump/outside")}, nil, "linked parent"},
		{"escaping-link", []*tar.Header{directory("rootfs"), link("rootfs/jump", "../../outside")}, nil, "symbolic link escapes"},
		{"hardlink", []*tar.Header{{Name: "manifest.json", Typeflag: tar.TypeLink, Linkname: "other", Format: tar.FormatPAX}}, nil, "unsupported runtime tar entry type"},
		{"fifo", []*tar.Header{{Name: "manifest.json", Typeflag: tar.TypeFifo, Format: tar.FormatPAX}}, nil, "unsupported runtime tar entry type"},
		{"pax-metadata", []*tar.Header{pax}, nil, "unsupported runtime PAX record"},
		{"oversized-file", []*tar.Header{oversized}, nil, "unsupported runtime tar format or metadata"},
		{"crc", nil, crc, "invalid runtime tar trailer or gzip checksum"},
		{"truncated-gzip", nil, empty[:len(empty)-4], "invalid runtime tar trailer or gzip checksum"},
		{"gzip-member", nil, append(bytes.Clone(empty), empty...), "trailing or changed data"},
		{"compressed-tail", nil, append(bytes.Clone(empty), 'x'), "trailing or changed data"},
		{"tar-tail", nil, encode(nil, true), "invalid runtime tar trailer or gzip checksum"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			archive := filepath.Join(parent, "runtime.tar.gz")
			destination := filepath.Join(parent, "unpacked")
			data := tc.data
			if data == nil {
				data = encode(tc.headers, false)
			}
			digest := sha256.Sum256(data)
			if err := os.WriteFile(archive, data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := UnpackRuntime(context.Background(), archive, destination, architecture, hex.EncodeToString(digest[:])); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("did not reject at the expected boundary %q: %v", tc.want, err)
			}
			if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("rejected archive was published", err)
			}
			if stages, _ := filepath.Glob(filepath.Join(parent, ".runtime-*")); len(stages) != 0 {
				t.Fatal("rejected archive left staging content", stages)
			}
		})
	}
}
