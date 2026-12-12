package releasearchive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io/fs"
	"reflect"
	"sort"
	"testing"
)

func fixture(windows bool) Archive {
	root := "fls-go_0.1.0-dev.1_linux_arm64"
	if windows {
		root = "fls-go_0.1.0-dev.1_windows_arm64"
	}
	archive := Archive{Root: root, Files: make(map[string]Entry)}
	for _, name := range AllowedFiles(root) {
		if name != "LICENSE" {
			archive.Files[name] = Entry{Data: []byte(name + " payload"), Mode: Mode(name)}
		}
	}
	return archive
}

func TestRoundTripAndDeterminism(t *testing.T) {
	for _, format := range []string{"tar.gz", "zip"} {
		t.Run(format, func(t *testing.T) {
			original := fixture(format == "zip")
			var first, second bytes.Buffer
			if err := Write(&first, original, format, 1796774400); err != nil {
				t.Fatal(err)
			}
			if err := Write(&second, original, format, 1796774400); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(first.Bytes(), second.Bytes()) {
				t.Fatal("not deterministic")
			}
			parsed, err := Read(bytes.NewReader(first.Bytes()), format)
			if err != nil || !reflect.DeepEqual(parsed, original) {
				t.Fatalf("roundtrip: %v %+v", err, parsed)
			}
			if _, err := Read(bytes.NewReader(first.Bytes()[:first.Len()/2]), format); err == nil {
				t.Fatal("accepted truncated archive")
			}
			if _, err := Read(bytes.NewReader(append(first.Bytes(), []byte("hidden")...)), format); err == nil {
				t.Fatal("accepted trailing payload")
			}
		})
	}
}

func TestTermuxArchiveIdentity(t *testing.T) {
	archive := fixture(false)
	archive.Root = "fls-go_0.1.0-dev.1_termux_arm64"
	var buffer bytes.Buffer
	if err := Write(&buffer, archive, "tar.gz", 1796774400); err != nil {
		t.Fatal(err)
	}
	parsed, err := Read(bytes.NewReader(buffer.Bytes()), "tar.gz")
	if err != nil || !reflect.DeepEqual(parsed, archive) {
		t.Fatal(parsed, err)
	}
	for _, root := range []string{"fls-go_0.1.0-dev.1_android_arm64", "fls-go_0.1.0-dev.1_termux_amd64", "fls-go_0.1.0-dev.1_termux_arm"} {
		archive.Root = root
		if err := Write(&bytes.Buffer{}, archive, "tar.gz", 1796774400); err == nil {
			t.Fatal("accepted unsupported Android root", root)
		}
	}
}

func TestWriteRejectsMissingForbiddenAndPermissions(t *testing.T) {
	for _, kind := range []string{"missing", "doc", "mode", "empty", "root", "format"} {
		t.Run(kind, func(t *testing.T) {
			archive := fixture(false)
			format := "tar.gz"
			switch kind {
			case "missing":
				delete(archive.Files, "manifest.json")
			case "doc":
				archive.Files["doc/PROGRESS.md"] = Entry{Data: []byte("private"), Mode: 0644}
			case "mode":
				entry := archive.Files["fls-go"]
				entry.Mode = 04755
				archive.Files["fls-go"] = entry
			case "empty":
				archive.Files["fls-go"] = Entry{Mode: 0755}
			case "root":
				archive.Root = "../fls-go"
			case "format":
				format = "zip"
			}
			if err := Write(&bytes.Buffer{}, archive, format, 1796774400); err == nil {
				t.Fatal("accepted invalid input")
			}
		})
	}
}

func rawTar(t *testing.T, change func(*tar.Header) []byte, extra *tar.Header) []byte {
	t.Helper()
	archive := fixture(false)
	var buffer bytes.Buffer
	gz := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(gz)
	write := func(header *tar.Header, data []byte) {
		if change != nil {
			if replacement := change(header); replacement != nil {
				data = replacement
			}
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	write(&tar.Header{Name: archive.Root + "/", Typeflag: tar.TypeDir, Mode: 0755}, nil)
	names := make([]string, 0, len(archive.Files))
	for name := range archive.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry := archive.Files[name]
		write(&tar.Header{Name: archive.Root + "/" + name, Typeflag: tar.TypeReg, Mode: int64(entry.Mode), Size: int64(len(entry.Data))}, entry.Data)
	}
	if extra != nil {
		data := []byte(nil)
		if extra.Size > 0 {
			data = bytes.Repeat([]byte("x"), int(extra.Size))
		}
		write(extra, data)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func rawZIP(t *testing.T, change func(*zip.FileHeader) []byte, extra *zip.FileHeader) []byte {
	t.Helper()
	archive := fixture(true)
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	write := func(header *zip.FileHeader, data []byte) {
		if change != nil {
			if replacement := change(header); replacement != nil {
				data = replacement
			}
		}
		member, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := member.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	header := &zip.FileHeader{Name: archive.Root + "/"}
	header.SetMode(fs.ModeDir | 0755)
	write(header, nil)
	names := make([]string, 0, len(archive.Files))
	for name := range archive.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry := archive.Files[name]
		header := &zip.FileHeader{Name: archive.Root + "/" + name}
		header.SetMode(entry.Mode)
		write(header, entry.Data)
	}
	if extra != nil {
		write(extra, []byte("x"))
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestTarRejectsDangerousMembers(t *testing.T) {
	if _, err := Read(bytes.NewReader(rawTar(t, nil, nil)), "tar.gz"); err != nil {
		t.Fatal("invalid test baseline:", err)
	}
	root := fixture(false).Root
	for _, name := range []string{"/absolute", root + "/../manifest.json", root + "/doc/PLAN.md", root + "/C:\\secret", root + "/manifest.json"} {
		for _, kind := range []byte{tar.TypeReg, tar.TypeSymlink, tar.TypeLink, tar.TypeChar} {
			t.Run(name+string(kind), func(t *testing.T) {
				header := &tar.Header{Name: name, Typeflag: kind, Mode: 0644, Linkname: "outside"}
				if kind == tar.TypeReg {
					header.Size = 1
					header.Linkname = ""
				}
				if _, err := Read(bytes.NewReader(rawTar(t, nil, header)), "tar.gz"); err == nil {
					t.Fatal("accepted unsafe tar")
				}
			})
		}
	}
}

func TestZIPRejectsLinksTraversalDuplicates(t *testing.T) {
	if _, err := Read(bytes.NewReader(rawZIP(t, nil, nil)), "zip"); err != nil {
		t.Fatal("invalid test baseline:", err)
	}
	root := fixture(true).Root
	for _, name := range []string{root + "/../manifest.json", root + "/doc/PLAN.md", root + "/manifest.json"} {
		for _, mode := range []fs.FileMode{0644, fs.ModeSymlink | 0777} {
			header := &zip.FileHeader{Name: name}
			header.SetMode(mode)
			if _, err := Read(bytes.NewReader(rawZIP(t, nil, header)), "zip"); err == nil {
				t.Fatal("accepted unsafe ZIP", name, mode)
			}
		}
	}
}

func TestTarRejectsPermissionAndDirectoryMutations(t *testing.T) {
	for _, kind := range []string{"directory-mode", "setuid", "directory-name", "directory-linkname"} {
		t.Run(kind, func(t *testing.T) {
			data := rawTar(t, func(header *tar.Header) []byte {
				switch {
				case kind == "directory-mode" && header.Typeflag == tar.TypeDir:
					header.Mode = 0777
				case kind == "directory-name" && header.Typeflag == tar.TypeDir:
					header.Name = header.Name[:len(header.Name)-1]
				case kind == "directory-linkname" && header.Typeflag == tar.TypeDir:
					header.Linkname = "outside"
				case kind == "setuid" && header.Typeflag == tar.TypeReg:
					header.Mode |= 04000
				}
				return nil
			}, nil)
			if _, err := Read(bytes.NewReader(data), "tar.gz"); err == nil {
				t.Fatal("accepted unsafe tar", kind)
			}
		})
	}
}

func TestZIPRejectsPermissionAndDirectoryMutations(t *testing.T) {
	for _, kind := range []string{"directory-mode", "setuid", "setgid", "sticky"} {
		t.Run(kind, func(t *testing.T) {
			data := rawZIP(t, func(header *zip.FileHeader) []byte {
				switch {
				case kind == "directory-mode" && header.Mode().IsDir():
					header.SetMode(fs.ModeDir | 0777)
				case kind == "setuid" && !header.Mode().IsDir():
					header.SetMode(header.Mode() | fs.ModeSetuid)
				case kind == "setgid" && !header.Mode().IsDir():
					header.SetMode(header.Mode() | fs.ModeSetgid)
				case kind == "sticky" && !header.Mode().IsDir():
					header.SetMode(header.Mode() | fs.ModeSticky)
				}
				return nil
			}, nil)
			if _, err := Read(bytes.NewReader(data), "zip"); err == nil {
				t.Fatal("accepted unsafe ZIP", kind)
			}
		})
	}
	t.Run("directory-payload", func(t *testing.T) {
		root := fixture(true).Root
		data := rawZIP(t, func(header *zip.FileHeader) []byte {
			if header.Mode().IsDir() {
				header.Name = root + "_"
				return []byte("x")
			}
			return nil
		}, nil)
		data = bytes.ReplaceAll(data, []byte(root+"_"), []byte(root+"/"))
		if _, err := Read(bytes.NewReader(data), "zip"); err == nil {
			t.Fatal("accepted directory payload")
		}
	})
}
