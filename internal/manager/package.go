package manager

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"debug/pe"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"fls-go/internal/releasearchive"
	"fls-go/internal/schema"
)

var versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(dev|rc)\.([1-9][0-9]*))?$`)
var commitPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)
var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type File struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode"`
}
type Manifest struct {
	Format    int    `json:"format_version"`
	Tag       string `json:"tag"`
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Channel   string `json:"channel"`
	BuildTime string `json:"build_time"`
	Platform  struct {
		ID   string `json:"id"`
		OS   string `json:"goos"`
		Arch string `json:"goarch"`
		CGO  int    `json:"cgo"`
	} `json:"platform"`
	Schema struct {
		Min int `json:"min"`
		Max int `json:"max"`
	} `json:"schema"`
	WebSHA256 string `json:"web_sha256"`
	WebFiles  []struct {
		Path   string `json:"path"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	} `json:"web_files"`
	Toolchains struct {
		Go   string `json:"go"`
		Node string `json:"node"`
		NPM  string `json:"npm"`
	} `json:"toolchains"`
	Files map[string]File `json:"files"`
}
type Package struct {
	Archive  releasearchive.Archive
	Manifest Manifest
}

// ReadPackage verifies an offline package against an explicit execution target,
// without executing its binaries or changing an installation.
func ReadPackage(packageDir, archive, checksums, target string) (Package, error) {
	if packageDir != "" && (archive != "" || checksums != "") || packageDir == "" && (archive == "" || checksums == "") {
		return Package{}, errors.New("provide a package directory or an archive with checksums")
	}
	return loadPackage(Options{PackageDir: packageDir, Archive: archive, Checksums: checksums}, target)
}

func digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func readFile(path string, maximum int64) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readRootFile(root, filepath.Base(path), maximum)
}
func readRootFile(root *os.Root, name string, maximum int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maximum {
		return nil, errors.New("empty, linked, special or oversized file")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, errors.New("file changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != info.Size() {
		return nil, errors.New("file size changed while reading")
	}
	return data, nil
}
func loadPackage(options Options, host string) (Package, error) {
	var archive releasearchive.Archive
	if options.PackageDir != "" {
		path, err := safePath(options.PackageDir)
		if err != nil {
			return Package{}, err
		}
		archive = releasearchive.Archive{Root: filepath.Base(path), Files: make(map[string]releasearchive.Entry)}
		entries, err := boundedDirectory(path, releasearchive.MaxEntries)
		if err != nil {
			return Package{}, err
		}
		if len(entries) > releasearchive.MaxEntries {
			return Package{}, errors.New("package member count exceeded")
		}
		var total int
		for _, entry := range entries {
			data, err := readFile(filepath.Join(path, entry.Name()), releasearchive.MaxMember)
			if err != nil {
				return Package{}, fmt.Errorf("%s: %w", entry.Name(), err)
			}
			total += len(data)
			if total > releasearchive.MaxExpanded {
				return Package{}, errors.New("package expanded size exceeded")
			}
			archive.Files[entry.Name()] = releasearchive.Entry{Data: data, Mode: releasearchive.Mode(entry.Name())}
		}
	} else {
		path, err := safePath(options.Archive)
		if err != nil {
			return Package{}, err
		}
		data, err := readFile(path, releasearchive.MaxArchive)
		if err != nil {
			return Package{}, err
		}
		checksumsPath, err := safePath(options.Checksums)
		if err != nil {
			return Package{}, err
		}
		sums, err := readFile(checksumsPath, 1<<20)
		if err != nil {
			return Package{}, err
		}
		found := false
		seen := make(map[string]bool)
		for _, line := range strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n") {
			line = strings.TrimSuffix(line, "\r")
			if len(line) < 67 || !digestPattern.MatchString(line[:64]) || line[64:66] != "  " {
				return Package{}, errors.New("invalid SHA256SUMS line")
			}
			name := line[66:]
			if name == "" || name == "." || strings.ContainsAny(name, "/\\:\x00") || seen[name] {
				return Package{}, errors.New("unsafe or duplicate checksum filename")
			}
			seen[name] = true
			if name == filepath.Base(path) {
				found = true
				if line[:64] != digest(data) {
					return Package{}, errors.New("archive SHA256 mismatch")
				}
			}
		}
		if !found {
			return Package{}, errors.New("archive is missing from SHA256SUMS")
		}
		format := "tar.gz"
		if strings.HasSuffix(path, ".zip") {
			format = "zip"
		} else if !strings.HasSuffix(path, ".tar.gz") {
			return Package{}, errors.New("unsupported archive extension")
		}
		archive, err = releasearchive.Read(bytes.NewReader(data), format)
		if err != nil {
			return Package{}, err
		}
		if filepath.Base(path) != archive.Root+"."+format {
			return Package{}, errors.New("archive filename/root mismatch")
		}
	}
	return validatePackage(archive, host)
}

func boundedDirectory(path string, maximum int) ([]os.DirEntry, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(maximum + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > maximum {
		return nil, errors.New("directory entry limit exceeded")
	}
	return entries, nil
}
func validatePackage(archive releasearchive.Archive, host string) (Package, error) {
	// Packages no longer ship a manifest.json file. Identity and schema range are
	// read statically from the linked fls-go binary itself.
	binData := archive.Files[binaryName("fls-go", host)].Data
	if len(binData) == 0 {
		return Package{}, errors.New("package binary is missing")
	}
	allowed := make(map[string]bool)
	for _, name := range releasearchive.AllowedFiles(archive.Root) {
		allowed[name] = true
	}
	filesMeta := make(map[string]File)
	for name, entry := range archive.Files {
		if !allowed[name] || len(entry.Data) == 0 || len(entry.Data) > releasearchive.MaxMember {
			return Package{}, fmt.Errorf("forbidden or invalid package member: %s", name)
		}
		filesMeta[name] = File{Size: int64(len(entry.Data)), SHA256: digest(entry.Data), Mode: uint32(releasearchive.Mode(name))}
	}
	for name := range allowed {
		if name != "LICENSE" && archive.Files[name].Data == nil {
			return Package{}, fmt.Errorf("missing package member: %s", name)
		}
	}

	identity, err := releasearchive.BinaryIdentity(binData)
	if err != nil {
		return Package{}, err
	}
	version, commit, buildTime := identity["version"], identity["commit"], identity["build_time"]
	if !versionPattern.MatchString(version) || !commitPattern.MatchString(commit) {
		return Package{}, errors.New("invalid binary version or commit identity")
	}
	manifest := Manifest{Format: 1, Version: version, Commit: commit, BuildTime: buildTime, Files: filesMeta}
	manifest.Tag = "v" + version
	manifest.Channel = "stable"
	if strings.Contains(version, "-dev.") {
		manifest.Channel = "dev"
	} else if strings.Contains(version, "-rc.") {
		manifest.Channel = "rc"
	}
	manifest.Toolchains.Go = "1.26.12"
	manifest.Toolchains.Node = "24.15.0"
	manifest.Toolchains.NPM = "11.17.0"

	parts := strings.Split(host, "_")
	manifest.Platform.OS = parts[0]
	if len(parts) > 1 {
		manifest.Platform.Arch = parts[1]
	}
	if host == "android_arm64" || host == "termux_arm64" {
		manifest.Platform.OS = "android"
		manifest.Platform.Arch = "arm64"
	}
	manifest.Platform.ID = parts[0] + "_" + manifest.Platform.Arch
	if host == "android_arm64" || host == "termux_arm64" {
		manifest.Platform.ID = "termux_arm64"
	}
	manifest.Platform.CGO = 0

	minS, _ := strconv.Atoi(identity["schema_min"])
	maxS, _ := strconv.Atoi(identity["schema_max"])
	manifest.Schema.Min, manifest.Schema.Max = minS, maxS
	if manifest.Schema.Min != schema.Current().Min || manifest.Schema.Max != schema.Current().Max {
		return Package{}, errors.New("package schema compatibility does not match this manager")
	}
	// Archive root must match binary version and host platform.
	expectedRoot := "fls-go_" + version + "_" + manifest.Platform.ID
	if archive.Root != expectedRoot {
		return Package{}, fail(4, "unsupported", "package root does not match its binary identity or native platform")
	}
	// Verify ELF/PE architecture matches host arch.
	if err := verifyBinaryArch(binData, manifest.Platform.OS, manifest.Platform.Arch); err != nil {
		return Package{}, fail(4, "unsupported", err.Error())
	}
	if err := validateBinary(binData, binaryName("fls-go", host), manifest); err != nil {
		return Package{}, fmt.Errorf("binary verification failed: %w", err)
	}
	return Package{Archive: archive, Manifest: manifest}, nil
}

func verifyBinaryArch(data []byte, goos, goarch string) error {
	if goos == "linux" || goos == "android" {
		obj, err := elf.NewFile(bytes.NewReader(data))
		if err != nil {
			return err
		}
		defer obj.Close()
		if goarch == "arm64" && obj.Machine != elf.EM_AARCH64 {
			return errors.New("ELF architecture is not arm64")
		}
		if goarch == "amd64" && obj.Machine != elf.EM_X86_64 {
			return errors.New("ELF architecture is not amd64")
		}
	} else {
		obj, err := pe.NewFile(bytes.NewReader(data))
		if err != nil {
			return err
		}
		defer obj.Close()
		if goarch == "arm64" && obj.Machine != pe.IMAGE_FILE_MACHINE_ARM64 {
			return errors.New("PE architecture is not arm64")
		}
		if goarch == "amd64" && obj.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
			return errors.New("PE architecture is not amd64")
		}
	}
	return nil
}

func validateBinary(data []byte, name string, manifest Manifest) error {
	info, err := buildinfo.Read(bytes.NewReader(data))
	if err != nil {
		return err
	}
	entry := "fls-go/cmd/" + strings.TrimSuffix(name, ".exe")
	settings := make(map[string]string)
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	if info.Path != entry || info.GoVersion != "go"+manifest.Toolchains.Go || settings["GOOS"] != manifest.Platform.OS || settings["GOARCH"] != manifest.Platform.Arch || settings["CGO_ENABLED"] != "0" || settings["-trimpath"] != "true" || settings["vcs.revision"] != manifest.Commit {
		return errors.New("binary entry/toolchain/platform/build identity mismatch")
	}
	return nil
}

func binaryName(name, host string) string {
	if strings.HasPrefix(host, "windows_") {
		return name + ".exe"
	}
	return name
}
func newerVersion(next, previous string) bool {
	a, b := versionPattern.FindStringSubmatch(next), versionPattern.FindStringSubmatch(previous)
	if a == nil || b == nil {
		return false
	}
	compareNumber := func(a, b string) int {
		if len(a) < len(b) {
			return -1
		}
		if len(a) > len(b) {
			return 1
		}
		return strings.Compare(a, b)
	}
	for i := 1; i <= 3; i++ {
		if comparison := compareNumber(a[i], b[i]); comparison != 0 {
			return comparison > 0
		}
	}
	rank := func(channel string) int {
		if channel == "dev" {
			return 0
		}
		if channel == "rc" {
			return 1
		}
		return 2
	}
	if rank(a[5]) != rank(b[5]) {
		return rank(a[5]) > rank(b[5])
	}
	return a[5] != "" && compareNumber(a[6], b[6]) > 0
}
