package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fixtureRootfs builds a tiny gzip tarball plus a matching lock file so the
// packer's locked-rootfs binding is exercised without the 30 MB real layer.
func fixtureRootfs(t *testing.T, dir, name string) (archivePath, lockPath string) {
	t.Helper()
	var gz bytes.Buffer
	zipWriter := gzip.NewWriter(&gz)
	tarWriter := tar.NewWriter(zipWriter)
	body := []byte("#!/bin/sh\necho " + name + "\n")
	if err := tarWriter.WriteHeader(&tar.Header{Name: "./bin/sh", Mode: 0755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarWriter.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	archivePath = filepath.Join(dir, "rootfs-"+name+".tar.gz")
	if err := os.WriteFile(archivePath, gz.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(gz.Bytes())
	lock := map[string]any{"format_version": 1,
		"repository":    map[string]any{"name": "registry.test/library/debian", "release": "trixie-slim"},
		"architectures": map[string]any{"aarch64": map[string]any{"layers": []any{map[string]any{"digest": "sha256:" + hex.EncodeToString(sum[:]), "size": len(gz.Bytes())}}}},
	}
	data, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	lockPath = filepath.Join(dir, "rootfs-"+name+".lock.json")
	if err := os.WriteFile(lockPath, data, 0644); err != nil {
		t.Fatal(err)
	}
	return archivePath, lockPath
}

func TestNativeAndroidModuleRelease(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// The command is invoked from the checkout by the release packaging adapter.
	t.Chdir(root)
	goTool := os.Getenv("GO")
	if goTool == "" {
		goTool = "go"
	}
	const version = "0.1.0-dev.1"
	const epoch = "1700000000"
	dir := t.TempDir()
	binary := filepath.Join(dir, "fls-go")
	buildBinary := func(goos string) {
		t.Helper()
		command := exec.Command(goTool, "build", "-trimpath", "-ldflags", "-X fls-go/internal/buildinfo.Version="+version, "-o", binary, "./cmd/fls-go")
		command.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=arm64", "CGO_ENABLED=0")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s cross-build: %v: %s", goos, err, output)
		}
	}
	for _, name := range []string{"LICENSE", "RUNNING.md", "THIRD_PARTY_NOTICES"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test "+name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	_, secondLock := fixtureRootfs(t, dir, "other")
	rootfs, rootfsLock := fixtureRootfs(t, dir, "pinned")
	pack := func(path string) error {
		return run([]string{"pack", "--version", version, "--epoch", epoch, "--from", dir, "--archive", path, "--rootfs", rootfs, "--rootfs-lock", rootfsLock})
	}
	verify := func(path, out string) error {
		return run([]string{"verify", "--version", version, "--epoch", epoch, "--archive", path, "--rootfs-lock", rootfsLock, "--out", out})
	}
	buildBinary("android")
	archive := filepath.Join(dir, "native.zip")
	if err := pack(archive); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(dir, "second.zip")
	if err := pack(second); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, archive), read(t, second)) {
		t.Fatal("identical inputs did not yield a reproducible ZIP")
	}
	out := t.TempDir()
	if err := verify(archive, out); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fls-go", "LICENSE", "RUNNING.md", "THIRD_PARTY_NOTICES"} {
		if !bytes.Equal(read(t, filepath.Join(dir, name)), read(t, filepath.Join(out, name))) {
			t.Fatalf("extracted %s differs from the release input", name)
		}
	}
	if err := verify(archive, out); err == nil {
		t.Fatal("verifier can overwrite an existing extraction")
	}

	tampered := filepath.Join(dir, "repacked.zip")
	repackChangedService(t, archive, tampered)
	refused := t.TempDir()
	if err := verify(tampered, refused); err == nil || !strings.Contains(err.Error(), "service.sh") {
		t.Fatalf("verifier accepted the repacked boot script: %v", err)
	}
	// The flashed module must advertise the release repository's version.json
	// so Magisk/KernelSU managers can offer in-app updates.
	prop := zipMember(t, archive, "module.prop")
	if !strings.Contains(string(prop), "updateJson=https://raw.githubusercontent.com/liyw0205/fls-go/main/version.json") {
		t.Fatalf("module.prop must pin the updateJson manifest: %s", prop)
	}
	if !strings.Contains(string(prop), "versionCode="+epoch) {
		t.Fatalf("module.prop versionCode must match the release epoch: %s", prop)
	}
	entries, err := os.ReadDir(refused)
	if err != nil || len(entries) != 0 {
		t.Fatalf("tampered module left extracted payloads: %v, %v", entries, err)
	}
	// A local header can disagree with the central directory. Installers and
	// Go's ZIP reader need to see exactly the same member and filename.
	changed := read(t, archive)
	localServiceName := bytes.Index(changed, []byte("service.sh"))
	if localServiceName < 30 || string(changed[localServiceName-30:localServiceName-26]) != "PK\x03\x04" {
		t.Fatal("ZIP fixture has no local service entry")
	}
	copy(changed[localServiceName:], "service.xx")
	if err := os.WriteFile(tampered, changed, 0644); err != nil {
		t.Fatal(err)
	}
	if err := verify(tampered, refused); err == nil || !strings.Contains(err.Error(), "ZIP encoding") {
		t.Fatalf("verifier accepted a misleading local header: %v", err)
	}

	buildBinary("linux")
	if err := pack(filepath.Join(dir, "linux.zip")); err == nil || !strings.Contains(err.Error(), "Android") {
		t.Fatalf("native Android packer accepted Linux ARM64: %v", err)
	}

	// The bundled rootfs must match the release lock: a foreign lock or a
	// replaced/removed payload must fail verification, never be re-blessed.
	if err := run([]string{"verify", "--version", version, "--epoch", epoch, "--archive", archive, "--rootfs-lock", secondLock}); err == nil || !strings.Contains(err.Error(), "locked layer") {
		t.Fatalf("verify accepted the module rootfs against a foreign lock: %v", err)
	}
	changedRootfs := filepath.Join(dir, "rootfs-changed.zip")
	repackReplaced(t, archive, changedRootfs, "rootfs.tar.gz", []byte("attacker controlled bytes that are not the locked Debian layer at all!!!"))
	if err := run([]string{"verify", "--version", version, "--epoch", epoch, "--archive", changedRootfs, "--rootfs-lock", rootfsLock}); err == nil {
		t.Fatal("verifier accepted a modified rootfs payload")
	}
	changedMeta := filepath.Join(dir, "rootfs-meta.zip")
	repackReplaced(t, archive, changedMeta, "rootfs.json", []byte("{\"format_version\":1,\"kind\":\"fls-go-module-rootfs\",\"sha256\":\"0000000000000000000000000000000000000000000000000000000000000000\",\"size\":1}"))
	if err := run([]string{"verify", "--version", version, "--epoch", epoch, "--archive", changedMeta, "--rootfs-lock", rootfsLock}); err == nil {
		t.Fatal("verifier accepted a rewritten rootfs manifest")
	}
	stripped := filepath.Join(dir, "rootfs-stripped.zip")
	repackWithout(t, archive, stripped, "rootfs.tar.gz")
	if err := run([]string{"verify", "--version", version, "--epoch", epoch, "--archive", stripped, "--rootfs-lock", rootfsLock}); err == nil {
		t.Fatal("verifier accepted a module ZIP without the bundled rootfs")
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func repackChangedService(t *testing.T, source, out string) {
	t.Helper()
	repack(t, source, out, "service.sh", []byte("#!/system/bin/sh\nexit 1\n"), false)
}

func repackReplaced(t *testing.T, source, out, member string, data []byte) {
	t.Helper()
	repack(t, source, out, member, data, false)
}

func repackWithout(t *testing.T, source, out, member string) {
	t.Helper()
	repack(t, source, out, member, nil, true)
}

func repack(t *testing.T, source, out, target string, payload []byte, drop bool) {
	t.Helper()
	archive, err := zip.OpenReader(source)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, member := range archive.File {
		if drop && member.Name == target {
			continue
		}
		header := member.FileHeader
		entry, err := writer.CreateHeader(&header)
		if err != nil {
			t.Fatal(err)
		}
		if target != "" && member.Name == target && !drop {
			if _, err := entry.Write(payload); err != nil {
				t.Fatal(err)
			}
			continue
		}
		reader, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		_, copyErr := io.Copy(entry, reader)
		closeErr := reader.Close()
		if copyErr != nil || closeErr != nil {
			t.Fatalf("repack %s: %v; %v", member.Name, copyErr, closeErr)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, buffer.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestLockSourceStaysRepoRelative(t *testing.T) {
	dir := t.TempDir()
	archivePath, lockPath := fixtureRootfs(t, dir, "rel")
	lock, lockBytes, err := readRootfsLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []struct{ path, want string }{
		{"/build/machine/rootfs.lock.json", "rootfs.lock.json"},
		{"/anything/packaging/proot/debian-rootfs.lock.json", "packaging/proot/debian-rootfs.lock.json"},
	} {
		manifest, err := buildRootfsManifest(lock, lockBytes, data, input.path)
		if err != nil {
			t.Fatal(err)
		}
		if manifest.LockSource != input.want {
			t.Fatalf("lock source leaked the build path: %s -> %s", input.path, manifest.LockSource)
		}
	}
}

func zipMember(t *testing.T, archive, name string) string {
	t.Helper()
	reader, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for _, member := range reader.File {
		if member.Name != name {
			continue
		}
		file, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, 1<<20))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	t.Fatalf("module ZIP has no %s member", name)
	return ""
}
