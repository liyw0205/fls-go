// Command android-module packages and verifies the rootless ZIP accepted by
// Magisk and KernelSU. Run it from the release source checkout.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"fls-go/internal/releasearchive"
)

//go:embed files
var templates embed.FS

const installerDir = "META-INF/com/google/android/"

var (
	packageFiles  = []string{"LICENSE", "RUNNING.md", "THIRD_PARTY_NOTICES", "fls-go"}
	moduleVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(dev|rc)\.[1-9][0-9]*)?$`)
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("expected pack or verify")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	from := flags.String("from", "", "directory containing fls-go and its release notices")
	archive := flags.String("archive", "", "module ZIP path")
	out := flags.String("out", "", "optional existing empty directory for extracted release files")
	version := flags.String("version", "", "module release version")
	epoch := flags.Int64("epoch", 0, "release source epoch")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *archive == "" || flags.NArg() != 0 || len(*version) > 79 || !moduleVersion.MatchString(*version) || *epoch < 315532800 || *epoch > 2147483647 {
		return errors.New("archive path, valid release version and Android-compatible source epoch required")
	}
	assets, err := moduleAssets(*version, *epoch)
	if err != nil {
		return err
	}
	switch args[0] {
	case "pack":
		if *from == "" || *out != "" {
			return errors.New("pack requires --from and does not accept --out")
		}
		for _, name := range packageFiles {
			data, err := readRegular(filepath.Join(*from, name), int64(memberLimit(name)))
			if err != nil {
				return err
			}
			assets[name] = data
		}
		if err := verifyBinary(assets["fls-go"], *version); err != nil {
			return err
		}
		return pack(*archive, assets, *epoch)
	case "verify":
		if *from != "" {
			return errors.New("verify does not accept --from")
		}
		return verify(*archive, assets, *version, *epoch, *out)
	default:
		return errors.New("expected pack or verify")
	}
}

func moduleAssets(version string, epoch int64) (map[string][]byte, error) {
	assets := make(map[string][]byte)
	for _, name := range []string{"ANDROID.md", "customize.sh", "service.sh", "action.sh", "uninstall.sh"} {
		data, err := templates.ReadFile("files/" + name)
		if err != nil {
			return nil, err
		}
		assets[name] = data
	}
	// Share the root-manager installer entrypoints with the optional PRoot ZIP.
	for _, name := range []string{"update-binary", "updater-script"} {
		path := installerDir + name
		data, err := readRegular(filepath.FromSlash("internal/prootruntime/modulefiles/"+path), 64<<10)
		if err != nil {
			return nil, err
		}
		assets[path] = data
	}
	assets["module.prop"] = fmt.Appendf(nil, "id=fls-go-native\nname=FLS Go (Native)\nversion=%s\nversionCode=%d\nauthor=FLS\ndescription=Native ARM64 Android FLS Go service\n", version, epoch)
	return assets, nil
}

func readRegular(path string, max int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > max {
		return nil, fmt.Errorf("expected nonempty regular file within size limit: %s", path)
	}
	return os.ReadFile(path)
}

func verifyBinary(data []byte, version string) error {
	object, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("expected Android ARM64 ELF: %w", err)
	}
	defer object.Close()
	if object.Machine != elf.EM_AARCH64 || object.Class != elf.ELFCLASS64 || object.Data != elf.ELFDATA2LSB || object.Type != elf.ET_DYN {
		return errors.New("expected Android ARM64 PIE")
	}
	interpreter := false
	for _, program := range object.Progs {
		if program.Type == elf.PT_INTERP && program.Filesz == uint64(len("/system/bin/linker64\x00")) {
			name, err := io.ReadAll(program.Open())
			interpreter = err == nil && string(name) == "/system/bin/linker64\x00"
		}
	}
	if !interpreter {
		return errors.New("expected native Android dynamic linker")
	}
	info, err := buildinfo.Read(bytes.NewReader(data))
	if err != nil {
		return err
	}
	settings := make(map[string]string)
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	if info.Path != "fls-go/cmd/fls-go" || settings["GOOS"] != "android" || settings["GOARCH"] != "arm64" || settings["CGO_ENABLED"] != "0" {
		return errors.New("expected native fls-go Android ARM64 Go build without CGO")
	}
	identity, err := releasearchive.BinaryIdentity(data)
	if err != nil {
		return err
	}
	if identity["version"] != version {
		return errors.New("fls-go linked version does not match module version")
	}
	return nil
}

func memberMode(name string) fs.FileMode {
	if name == "fls-go" || strings.HasSuffix(name, ".sh") || name == installerDir+"update-binary" {
		return 0755
	}
	return 0644
}

func memberLimit(name string) uint64 {
	if name == "fls-go" {
		return releasearchive.MaxMember
	}
	return 4 << 20 // scripts and release notices
}

func pack(path string, assets map[string][]byte, epoch int64) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	err = writeZIP(file, assets, epoch)
	if err == nil {
		info, statErr := file.Stat()
		if statErr != nil {
			err = statErr
		} else if info.Size() > releasearchive.MaxArchive {
			err = errors.New("module ZIP exceeds size limit")
		}
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func writeZIP(output io.Writer, assets map[string][]byte, epoch int64) error {
	writer := zip.NewWriter(output)
	names := make([]string, 0, len(assets))
	for name := range assets {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Unix(epoch, 0).UTC()}
		header.SetMode(memberMode(name))
		entry, err := writer.CreateHeader(header)
		if err != nil {
			return err
		}
		if _, err = entry.Write(assets[name]); err != nil {
			return err
		}
	}
	return writer.Close()
}

func verify(path string, assets map[string][]byte, version string, epoch int64, out string) error {
	data, err := readRegular(path, releasearchive.MaxArchive)
	if err != nil {
		return err
	}
	if len(data) < 22 || string(data[:4]) != "PK\x03\x04" || string(data[len(data)-22:len(data)-18]) != "PK\x05\x06" {
		return errors.New("invalid module ZIP framing")
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	if archive.Comment != "" || len(archive.File) != len(assets)+len(packageFiles) {
		return errors.New("unexpected module ZIP layout")
	}
	seen := make(map[string]bool)
	for _, member := range archive.File {
		expected, isAsset := assets[member.Name]
		if (!isAsset && !slices.Contains(packageFiles, member.Name)) || seen[member.Name] {
			return fmt.Errorf("unexpected or duplicate module member: %s", member.Name)
		}
		seen[member.Name] = true
		if member.Mode() != memberMode(member.Name) || member.Flags&1 != 0 || member.Comment != "" || member.UncompressedSize64 == 0 || member.UncompressedSize64 > memberLimit(member.Name) {
			return fmt.Errorf("invalid metadata for module member: %s", member.Name)
		}
		if isAsset && member.UncompressedSize64 != uint64(len(expected)) {
			return fmt.Errorf("module asset does not match release source: %s", member.Name)
		}
		reader, err := member.Open()
		if err != nil {
			return err
		}
		content, err := io.ReadAll(io.LimitReader(reader, int64(member.UncompressedSize64)+1))
		if err := errors.Join(err, reader.Close()); err != nil {
			return err
		}
		if uint64(len(content)) != member.UncompressedSize64 {
			return fmt.Errorf("size mismatch for module member: %s", member.Name)
		}
		if isAsset {
			if !bytes.Equal(content, expected) {
				return fmt.Errorf("module asset does not match release source: %s", member.Name)
			}
		} else {
			assets[member.Name] = content
		}
	}
	// Go reads the central directory, but the root manager's unzip can read
	// local ZIP headers. Require the deterministic encoding to bind both views.
	expectedZIP := sha256.New()
	if err := writeZIP(expectedZIP, assets, epoch); err != nil {
		return err
	}
	actualZIP := sha256.Sum256(data)
	if !bytes.Equal(expectedZIP.Sum(nil), actualZIP[:]) {
		return errors.New("unexpected module ZIP encoding")
	}
	if err := verifyBinary(assets["fls-go"], version); err != nil {
		return err
	}
	if out == "" {
		return nil
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return errors.New("module extraction directory must be empty")
	}
	for _, name := range packageFiles {
		file, err := os.OpenFile(filepath.Join(out, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, memberMode(name))
		if err != nil {
			return err
		}
		_, err = file.Write(assets[name])
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
	}
	return nil
}
