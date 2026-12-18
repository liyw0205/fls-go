package manager

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"debug/pe"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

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
	if len(archive.Files["manifest.json"].Data) > 1<<20 {
		return Package{}, errors.New("oversized manifest")
	}
	var manifest Manifest
	if err := json.Unmarshal(archive.Files["manifest.json"].Data, &manifest); err != nil {
		return Package{}, err
	}
	var raw struct {
		Schema map[string]json.RawMessage `json:"schema"`
	}
	if err := json.Unmarshal(archive.Files["manifest.json"].Data, &raw); err != nil || len(raw.Schema) != 2 || raw.Schema["min"] == nil || raw.Schema["max"] == nil {
		return Package{}, errors.New("missing explicit schema compatibility")
	}
	compatibility := schema.Current()
	tagValid := manifest.Tag == "v"+manifest.Version || manifest.Tag == "" && strings.Contains(manifest.Version, "-dev.")
	if manifest.Format != 1 || !versionPattern.MatchString(manifest.Version) || !tagValid || !commitPattern.MatchString(manifest.Commit) || manifest.Schema.Min != compatibility.Min || manifest.Schema.Max != compatibility.Max {
		return Package{}, errors.New("invalid package identity or unsupported schema")
	}
	if _, err := time.Parse(time.RFC3339, manifest.BuildTime); err != nil {
		return Package{}, errors.New("invalid build time")
	}
	channel := "stable"
	if strings.Contains(manifest.Version, "-dev.") {
		channel = "dev"
	} else if strings.Contains(manifest.Version, "-rc.") {
		channel = "rc"
	}
	if manifest.Channel != channel {
		return Package{}, errors.New("package channel mismatch")
	}
	target := manifest.Platform.OS + "_" + manifest.Platform.Arch
	if target != host {
		return Package{}, fail(4, "unsupported", "package does not match the native platform")
	}
	packageID := target
	if target == "android_arm64" {
		packageID = "termux_arm64"
	}
	if manifest.Platform.ID != packageID || manifest.Platform.CGO != 0 || (manifest.Platform.OS != "linux" && manifest.Platform.OS != "windows" && target != "android_arm64") || (manifest.Platform.Arch != "amd64" && manifest.Platform.Arch != "arm64") {
		return Package{}, errors.New("invalid release platform")
	}
	if archive.Root != "fls-go_"+manifest.Version+"_"+packageID {
		return Package{}, errors.New("package directory/root identity mismatch")
	}
	allowed := make(map[string]bool)
	for _, name := range releasearchive.AllowedFiles(archive.Root) {
		allowed[name] = true
	}
	if len(archive.Files) != len(manifest.Files)+1 {
		return Package{}, errors.New("manifest member count mismatch")
	}
	for name, entry := range archive.Files {
		if !allowed[name] || len(entry.Data) == 0 || len(entry.Data) > releasearchive.MaxMember {
			return Package{}, errors.New("forbidden or invalid package member")
		}
		if name == "manifest.json" {
			continue
		}
		file, ok := manifest.Files[name]
		if !ok || file.Size != int64(len(entry.Data)) || file.SHA256 != digest(entry.Data) || file.Mode != uint32(releasearchive.Mode(name)) {
			return Package{}, fmt.Errorf("package file hash/size/mode mismatch: %s", name)
		}
	}
	for name := range allowed {
		if name != "LICENSE" && archive.Files[name].Data == nil {
			return Package{}, fmt.Errorf("missing package member: %s", name)
		}
	}
	for _, name := range []string{binaryName("fls-go", host), binaryName("fls-goctl", host)} {
		if err := validateBinary(archive.Files[name].Data, name, manifest); err != nil {
			return Package{}, fmt.Errorf("%s: %w", name, err)
		}
	}
	return Package{Archive: archive, Manifest: manifest}, nil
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
	if info.Path != entry || info.GoVersion != "go"+manifest.Toolchains.Go || info.GoVersion != "go1.26.12" || settings["GOOS"] != manifest.Platform.OS || settings["GOARCH"] != manifest.Platform.Arch || settings["CGO_ENABLED"] != "0" || settings["-trimpath"] != "true" || settings["vcs.revision"] != manifest.Commit || settings["vcs.modified"] != "false" {
		return errors.New("binary entry/toolchain/platform/build identity mismatch")
	}
	if manifest.Platform.OS == "linux" || manifest.Platform.OS == "android" {
		object, err := elf.NewFile(bytes.NewReader(data))
		if err != nil {
			return err
		}
		defer object.Close()
		machine := elf.EM_X86_64
		if manifest.Platform.Arch == "arm64" {
			machine = elf.EM_AARCH64
		}
		if object.Machine != machine {
			return errors.New("ELF machine mismatch")
		}
	} else {
		object, err := pe.NewFile(bytes.NewReader(data))
		if err != nil {
			return err
		}
		defer object.Close()
		machine := uint16(pe.IMAGE_FILE_MACHINE_AMD64)
		if manifest.Platform.Arch == "arm64" {
			machine = pe.IMAGE_FILE_MACHINE_ARM64
		}
		if object.Machine != machine {
			return errors.New("PE machine mismatch")
		}
	}
	identity, err := releasearchive.BinaryIdentity(data)
	if err != nil {
		return err
	}
	if identity["version"] != manifest.Version || identity["commit"] != manifest.Commit || identity["build_time"] != manifest.BuildTime {
		return errors.New("linked binary identity mismatch")
	}
	files, webSHA, err := releasearchive.EmbeddedWeb(data)
	if err != nil {
		return err
	}
	if webSHA != manifest.WebSHA256 || len(files) != len(manifest.WebFiles) {
		return errors.New("embedded Web digest/count mismatch")
	}
	seen := make(map[string]bool)
	for _, file := range manifest.WebFiles {
		content, ok := files[file.Path]
		if !ok || seen[file.Path] || int64(len(content)) != file.Size || digest(content) != file.SHA256 {
			return errors.New("embedded Web member mismatch")
		}
		seen[file.Path] = true
	}
	var metadata struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
		Node    string `json:"node"`
		NPM     string `json:"npm"`
	}
	if err := json.Unmarshal(files["build.json"], &metadata); err != nil {
		return err
	}
	if metadata.Version != manifest.Version || metadata.Commit != manifest.Commit || metadata.Node != manifest.Toolchains.Node || metadata.NPM != manifest.Toolchains.NPM {
		return errors.New("embedded Web build identity mismatch")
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
