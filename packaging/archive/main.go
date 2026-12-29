package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"debug/pe"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"fls-go/internal/releasearchive"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func digest(data []byte) string { value := sha256.Sum256(data); return hex.EncodeToString(value[:]) }
func readBounded(reader io.Reader, maximum int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum {
		return nil, errors.New("file size limit exceeded")
	}
	return data, nil
}
func readPackageDir(from, rootName string) (releasearchive.Archive, error) {
	archive := releasearchive.Archive{Root: rootName, Files: make(map[string]releasearchive.Entry)}
	root, err := os.OpenRoot(from)
	if err != nil {
		return archive, err
	}
	defer root.Close()
	entries, err := os.ReadDir(from)
	if err != nil {
		return archive, err
	}
	for _, entry := range entries {
		info, err := root.Lstat(entry.Name())
		if err != nil {
			return archive, err
		}
		if !info.Mode().IsRegular() {
			return archive, errors.New("non-regular package member")
		}
		file, err := root.Open(entry.Name())
		if err != nil {
			return archive, err
		}
		data, err := readBounded(file, releasearchive.MaxMember)
		file.Close()
		if err != nil {
			return archive, err
		}
		archive.Files[entry.Name()] = releasearchive.Entry{Data: data, Mode: releasearchive.Mode(entry.Name())}
	}
	return archive, nil
}
func run() error {
	if len(os.Args) < 2 {
		return errors.New("expected pack, inspect, inspect-dir, extract or modules")
	}
	if os.Args[1] == "modules" {
		if len(os.Args) != 2 {
			return errors.New("unexpected modules argument")
		}
		decoder := json.NewDecoder(io.LimitReader(os.Stdin, 4<<20))
		modules := make([]map[string]any, 0)
		for {
			var module map[string]any
			if err := decoder.Decode(&module); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return err
			}
			modules = append(modules, module)
			if len(modules) > 10000 {
				return errors.New("module count limit exceeded")
			}
		}
		return json.NewEncoder(os.Stdout).Encode(modules)
	}
	flags := flag.NewFlagSet("archive", flag.ContinueOnError)
	from := flags.String("from", "", "package directory")
	output := flags.String("out", "", "archive path")
	rootName := flags.String("root-name", "", "archive root")
	epoch := flags.Int64("epoch", 0, "source epoch")
	format := flags.String("format", "", "archive format")
	input := flags.String("archive", "", "archive to inspect")
	webDir := flags.String("web-dist", "", "expected Web assets")
	if err := flags.Parse(os.Args[2:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected argument")
	}
	var archive releasearchive.Archive
	var err error
	switch os.Args[1] {
	case "pack", "inspect-dir":
		archive, err = readPackageDir(*from, *rootName)
		if err != nil {
			return err
		}
		if os.Args[1] == "pack" {
			file, err := os.OpenFile(*output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
			if err != nil {
				return err
			}
			err = releasearchive.Write(file, archive, *format, *epoch)
			return errors.Join(err, file.Close())
		}
	case "inspect", "extract":
		file, err := os.Open(*input)
		if err != nil {
			return err
		}
		defer file.Close()
		kind := "tar.gz"
		if strings.HasSuffix(*input, ".zip") {
			kind = "zip"
		}
		archive, err = releasearchive.Read(file, kind)
		if err != nil {
			return err
		}
		if os.Args[1] == "extract" {
			if err := releasearchive.Extract(archive, *output); err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]string{"root": archive.Root})
		}
	default:
		return errors.New("unknown archive command")
	}
	var manifest map[string]any
	assets := make(map[string][]byte)
	if *webDir == "" {
		return errors.New("Web dist is required for binary verification")
	}
	err = filepath.WalkDir(*webDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return errors.New("linked Web asset")
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(*webDir, path)
		if err != nil {
			return err
		}
		assets[filepath.ToSlash(name)] = data
		return nil
	})
	if err != nil {
		return err
	}
	files := make(map[string]any)
	binaries := make(map[string]any)
	for name, entry := range archive.Files {
		files[name] = map[string]any{"size": len(entry.Data), "sha256": digest(entry.Data), "mode": uint32(entry.Mode)}
		if releasearchive.Mode(name) != 0755 {
			continue
		}
		info, err := buildinfo.Read(bytes.NewReader(entry.Data))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		identity, err := releasearchive.BinaryIdentity(entry.Data)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		settings := make(map[string]string)
		for _, setting := range info.Settings {
			settings[setting.Key] = setting.Value
		}
		binaryFormat := ""
		machine := ""
		if object, err := elf.NewFile(bytes.NewReader(entry.Data)); err == nil {
			binaryFormat = "elf"
			machine = object.Machine.String()
			object.Close()
		} else if object, err := pe.NewFile(bytes.NewReader(entry.Data)); err == nil {
			binaryFormat = "pe"
			switch object.Machine {
			case pe.IMAGE_FILE_MACHINE_AMD64:
				machine = "amd64"
			case pe.IMAGE_FILE_MACHINE_ARM64:
				machine = "arm64"
			}
			object.Close()
		} else {
			return errors.New("unsupported binary format")
		}
		for path, data := range assets {
			if len(data) == 0 || !bytes.Contains(entry.Data, data) {
				return fmt.Errorf("%s is missing embedded Web asset %s", name, path)
			}
		}
		binaries[name] = map[string]any{"go_version": info.GoVersion, "path": info.Path, "identity": identity, "settings": settings, "format": binaryFormat, "machine": machine, "embedded_web_files": len(assets)}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"root": archive.Root, "files": files, "binaries": binaries, "manifest": manifest})
}
