package main

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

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
	pack := func(path string) error {
		return run([]string{"pack", "--version", version, "--epoch", epoch, "--from", dir, "--archive", path})
	}
	verify := func(path, out string) error {
		return run([]string{"verify", "--version", version, "--epoch", epoch, "--archive", path, "--out", out})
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
	archive, err := zip.OpenReader(source)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for _, member := range archive.File {
		header := member.FileHeader
		entry, err := writer.CreateHeader(&header)
		if err != nil {
			t.Fatal(err)
		}
		if member.Name == "service.sh" {
			if _, err := io.WriteString(entry, "#!/system/bin/sh\nexit 1\n"); err != nil {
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
	if err := os.WriteFile(out, data.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}
