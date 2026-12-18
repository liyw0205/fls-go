//go:build linux || android

package prootruntime

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fls-go/internal/manager"
)

func TestModuleZIPRejectsUnsafeLayoutAndPayloads(t *testing.T) {
	manifest := ModuleManifest{FormatVersion: 2, ID: "fls-go", Architecture: "aarch64", Version: "0.1.0-dev.1", Commit: strings.Repeat("a", 40), BuildTime: "2026-12-18T00:00:00Z", RuntimeSHA256: strings.Repeat("b", 64), NativePackage: "fls-go_0.1.0-dev.1_termux_arm64.tar.gz", LinuxPackage: "fls-go_0.1.0-dev.1_linux_arm64.tar.gz", Files: make(map[string]manager.File)}
	files := moduleTemplates(manifest)
	for _, name := range []string{"fls-goctl", "runtime.tar.gz", manifest.NativePackage, manifest.LinuxPackage} {
		files[name] = []byte("fixture payload " + name)
	}
	for name, data := range files {
		manifest.Files[name] = manager.File{Size: int64(len(data)), SHA256: moduleDigest(data), Mode: uint32(moduleMode(name))}
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	files["module.json"] = data
	encode := func(mutate func(*zip.FileHeader, *[]byte), extra string) []byte {
		var content bytes.Buffer
		writer := zip.NewWriter(&content)
		for _, name := range append(moduleNames(manifest), "module.json") {
			header := &zip.FileHeader{Name: name, Method: zip.Store}
			header.SetMode(moduleMode(name))
			data := bytes.Clone(files[name])
			if mutate != nil {
				mutate(header, &data)
			}
			member, err := writer.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := member.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		if extra != "" {
			header := &zip.FileHeader{Name: extra, Method: zip.Store}
			header.SetMode(0644)
			member, err := writer.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			member.Write([]byte("unexpected"))
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return content.Bytes()
	}
	check := func(t *testing.T, data []byte, want string) {
		parent := t.TempDir()
		archive, stage := filepath.Join(parent, "module.zip"), filepath.Join(parent, "stage")
		if err := os.WriteFile(archive, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(stage, 0700); err != nil {
			t.Fatal(err)
		}
		got, digest, err := extractModuleZIP(context.Background(), archive, stage)
		if want != "" {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("want %q; got %v", want, err)
			}
			if _, err := os.Stat(filepath.Join(parent, "outside")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("wrote outside staging", err)
			}
			return
		}
		if err != nil || got.Version != manifest.Version || digest != moduleDigest(data) {
			t.Fatal(got, digest, err)
		}
		for name, expected := range files {
			actual, err := os.ReadFile(filepath.Join(stage, name))
			if err != nil || !bytes.Equal(actual, expected) {
				t.Fatal(name, err)
			}
		}
		// A self-consistent ZIP must still fail the complete-program trust boundary.
		if err := verifyModuleStage(context.Background(), stage, got); err == nil || !strings.Contains(err.Error(), "native module package") {
			t.Fatal("accepted fake complete package", err)
		}
	}
	check(t, encode(nil, ""), "")
	cases := []struct {
		name, want string
		mutate     func(*zip.FileHeader, *[]byte)
		extra      string
	}{
		{"extra", "member count", nil, "extra"},
		{"duplicate", "duplicate", func(h *zip.FileHeader, _ *[]byte) {
			if h.Name == "service.sh" {
				h.Name = "action.sh"
			}
		}, ""},
		{"traversal", "unsafe", func(h *zip.FileHeader, _ *[]byte) {
			if h.Name == "service.sh" {
				h.Name = "../outside"
			}
		}, ""},
		{"unknown-nested", "unsafe", func(h *zip.FileHeader, _ *[]byte) {
			if h.Name == "service.sh" {
				h.Name = "META-INF/untrusted/service.sh"
			}
		}, ""},
		{"absolute", "unsafe", func(h *zip.FileHeader, _ *[]byte) {
			if h.Name == "service.sh" {
				h.Name = "/outside"
			}
		}, ""},
		{"link", "metadata", func(h *zip.FileHeader, _ *[]byte) {
			if h.Name == "service.sh" {
				h.SetMode(os.ModeSymlink | 0755)
			}
		}, ""},
		{"privileged", "metadata", func(h *zip.FileHeader, _ *[]byte) {
			if h.Name == "service.sh" {
				h.SetMode(os.ModeSetuid | 0755)
			}
		}, ""},
		{"wrong-name", "layout mismatch", func(h *zip.FileHeader, _ *[]byte) {
			if h.Name == "service.sh" {
				h.Name = "other.sh"
			}
		}, ""},
		{"wrong-size", "size mismatch", func(h *zip.FileHeader, d *[]byte) {
			if h.Name == "service.sh" {
				*d = append(*d, 'x')
			}
		}, ""},
		{"wrong-hash", "digest mismatch", func(h *zip.FileHeader, d *[]byte) {
			if h.Name == "service.sh" {
				(*d)[0] ^= 1
			}
		}, ""},
		{"unknown-json", "unknown field", func(h *zip.FileHeader, d *[]byte) {
			if h.Name == "module.json" {
				*d = append([]byte(`{"unknown":1,`), (*d)[1:]...)
			}
		}, ""},
		{"trailing-json", "trailing", func(h *zip.FileHeader, d *[]byte) {
			if h.Name == "module.json" {
				*d = append(*d, []byte(` {}`)...)
			}
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { check(t, encode(tc.mutate, tc.extra), tc.want) })
	}
	native := manager.Manifest{Version: "0.1.0-dev.1", Commit: strings.Repeat("a", 40), BuildTime: manifest.BuildTime, WebSHA256: strings.Repeat("b", 64)}
	linux := native
	native.Platform.OS, linux.Platform.OS = "android", "linux"
	if !sameModulePackages(native, linux) {
		t.Fatal("rejected same identity across platforms")
	}
	linux.WebSHA256 = strings.Repeat("c", 64)
	if sameModulePackages(native, linux) {
		t.Fatal("accepted different embedded Web identity")
	}
}
