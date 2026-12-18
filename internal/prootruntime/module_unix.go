//go:build linux || android

package prootruntime

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"fls-go/internal/manager"
	"fls-go/internal/platform"
	"fls-go/internal/releasearchive"
)

//go:embed all:modulefiles
var moduleScripts embed.FS

const maxModuleSize = int64(1536 << 20)

const (
	moduleUpdateBinary  = "META-INF/com/google/android/update-binary"
	moduleUpdaterScript = "META-INF/com/google/android/updater-script"
)

func moduleMode(name string) os.FileMode {
	if name == "fls-goctl" || name == moduleUpdateBinary || strings.HasSuffix(name, ".sh") {
		return 0755
	}
	return 0644
}

func moduleTemplates(manifest ModuleManifest) map[string][]byte {
	files := make(map[string][]byte)
	for _, name := range []string{"customize.sh", "service.sh", "action.sh", "uninstall.sh"} {
		files[name], _ = moduleScripts.ReadFile("modulefiles/" + name)
	}
	for _, name := range []string{moduleUpdateBinary, moduleUpdaterScript} {
		files[name], _ = moduleScripts.ReadFile("modulefiles/" + name)
	}
	stamp, _ := time.Parse(time.RFC3339, manifest.BuildTime)
	files["module.prop"] = []byte(fmt.Sprintf("id=fls-go\nname=FLS Go\nversion=%s\nversionCode=%d\nauthor=FLS\ndescription=Offline arm64 FLS Go proot deployment\n", manifest.Version, stamp.Unix()))
	return files
}

func moduleNames(manifest ModuleManifest) []string {
	names := []string{"module.prop", "customize.sh", "service.sh", "action.sh", "uninstall.sh", moduleUpdateBinary, moduleUpdaterScript, "fls-goctl", "runtime.tar.gz", manifest.NativePackage, manifest.LinuxPackage}
	sort.Strings(names)
	return names
}

func moduleFileLimit(name string) int64 {
	if name == "runtime.tar.gz" {
		return maxRuntimeArchiveSize
	}
	if name == "fls-goctl" || strings.HasSuffix(name, ".tar.gz") {
		return releasearchive.MaxArchive
	}
	return 1 << 20
}

func validateModuleManifest(manifest ModuleManifest) error {
	if manifest.FormatVersion != 2 || manifest.ID != "fls-go" || manifest.Architecture != "aarch64" ||
		manifest.Version == "" || len(manifest.Version) > 64 || strings.ContainsAny(manifest.Version, "/\\:\x00\r\n") ||
		!validSHA256(manifest.RuntimeSHA256) || len(manifest.Commit) != 40 {
		return errors.New("invalid module identity")
	}
	if _, err := hex.DecodeString(manifest.Commit); err != nil || strings.ToLower(manifest.Commit) != manifest.Commit {
		return errors.New("invalid module commit")
	}
	stamp, err := time.Parse(time.RFC3339, manifest.BuildTime)
	if err != nil || stamp.Unix() < 315532800 || stamp.Unix() > 2147483647 {
		return errors.New("invalid module build time")
	}
	if manifest.NativePackage != "fls-go_"+manifest.Version+"_termux_arm64.tar.gz" || manifest.LinuxPackage != "fls-go_"+manifest.Version+"_linux_arm64.tar.gz" || len(manifest.Files) != 11 {
		return errors.New("invalid module payload layout")
	}
	var total int64
	for _, name := range moduleNames(manifest) {
		file, ok := manifest.Files[name]
		if !ok || !validSHA256(file.SHA256) || file.Size <= 0 || file.Size > moduleFileLimit(name) || file.Mode != uint32(moduleMode(name)) {
			return fmt.Errorf("invalid module file metadata: %s", name)
		}
		total += file.Size
	}
	if total > maxModuleSize {
		return errors.New("module expanded size exceeded")
	}
	return nil
}

func moduleDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// copyModuleFile also checks identity and size; it never follows a source link.
func copyModuleFile(ctx context.Context, source string, output io.Writer, maximum int64) (manager.File, error) {
	if err := checkedPath(source); err != nil {
		return manager.File{}, err
	}
	before, err := os.Lstat(source)
	if err != nil {
		return manager.File{}, err
	}
	if !before.Mode().IsRegular() || before.Size() <= 0 || before.Size() > maximum {
		return manager.File{}, errors.New("invalid module source file")
	}
	file, err := os.Open(source)
	if err != nil {
		return manager.File{}, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(before, actual) {
		return manager.File{}, errors.New("module source changed while opening")
	}
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(output, digest), io.LimitReader(runtimeArchiveReader{ctx, file}, maximum+1))
	after, statErr := file.Stat()
	if err != nil {
		return manager.File{}, err
	}
	if statErr != nil || n != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return manager.File{}, errors.New("module source changed while reading")
	}
	return manager.File{Size: n, SHA256: hex.EncodeToString(digest.Sum(nil))}, nil
}

func moduleRead(path string, maximum int64) ([]byte, error) {
	var data bytes.Buffer
	_, err := copyModuleFile(context.Background(), path, &data, maximum)
	return data.Bytes(), err
}

func sameModulePackages(native, linux manager.Manifest) bool {
	native.Platform, linux.Platform = manager.Manifest{}.Platform, manager.Manifest{}.Platform
	native.Files, linux.Files = nil, nil
	return reflect.DeepEqual(native, linux)
}

func modulePackage(stage, name, target string) (manager.Package, error) {
	return manager.ReadPackage("", filepath.Join(stage, name), filepath.Join(stage, "SHA256SUMS"), target)
}

// verifyModuleStage validates without executing any member or touching a live root.
func verifyModuleStage(ctx context.Context, stage string, manifest ModuleManifest) error {
	for name, expected := range moduleTemplates(manifest) {
		data, err := moduleRead(filepath.Join(stage, name), 1<<20)
		if err != nil || !bytes.Equal(data, expected) {
			return fmt.Errorf("module template mismatch: %s", name)
		}
	}
	sums := ""
	for _, name := range []string{manifest.NativePackage, manifest.LinuxPackage} {
		sums += manifest.Files[name].SHA256 + "  " + name + "\n"
	}
	if err := os.WriteFile(filepath.Join(stage, "SHA256SUMS"), []byte(sums), 0600); err != nil {
		return err
	}
	native, err := modulePackage(stage, manifest.NativePackage, "android_arm64")
	if err != nil {
		return fmt.Errorf("native module package: %w", err)
	}
	linux, err := modulePackage(stage, manifest.LinuxPackage, "linux_arm64")
	if err != nil {
		return fmt.Errorf("Linux module package: %w", err)
	}
	if !sameModulePackages(native.Manifest, linux.Manifest) || native.Manifest.Version != manifest.Version || native.Manifest.Commit != manifest.Commit || native.Manifest.BuildTime != manifest.BuildTime {
		return errors.New("module program identities differ")
	}
	bootstrap := native.Archive.Files["fls-goctl"].Data
	if moduleDigest(bootstrap) != manifest.Files["fls-goctl"].SHA256 || int64(len(bootstrap)) != manifest.Files["fls-goctl"].Size {
		return errors.New("bootstrap differs from the native complete package")
	}
	_, err = UnpackRuntime(ctx, filepath.Join(stage, "runtime.tar.gz"), filepath.Join(stage, "source"), manifest.Architecture, manifest.Files["runtime.tar.gz"].SHA256)
	if err != nil {
		return err
	}
	digest, err := verifiedRuntimeDigest(stage, "source", manifest.Architecture)
	if err != nil {
		return err
	}
	if digest != manifest.RuntimeSHA256 {
		return errors.New("module runtime manifest mismatch")
	}
	return ctx.Err()
}

func finishModuleResult(result *ModuleResult, err error) {
	if err != nil {
		if result.State == "" {
			result.State = "failed"
		} else if result.State == "packed" || result.State == "installed" || result.State == "verified" {
			result.State = "unknown"
		}
		result.Error = errorMessage(err)
	}
}

func PackModule(ctx context.Context, options ModuleOptions) (result ModuleResult, resultErr error) {
	result.Stage = "preflight"
	defer func() { finishModuleResult(&result, resultErr) }()
	if !validSHA256(options.ArchiveSHA256) {
		return result, ErrArguments
	}
	parent, err := openRuntimeArchiveParent(options.Destination)
	if err != nil {
		return result, err
	}
	defer parent.Close()
	stage, err := os.MkdirTemp(filepath.Dir(options.Destination), ".module-build-")
	if err != nil {
		return result, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(stage)) }()
	native, err := manager.ReadPackage(options.NativePackageDir, "", "", "android_arm64")
	if err != nil {
		return result, err
	}
	linux, err := manager.ReadPackage(options.PackageDir, "", "", "linux_arm64")
	if err != nil {
		return result, err
	}
	if !sameModulePackages(native.Manifest, linux.Manifest) {
		return result, errors.New("module program identities differ")
	}
	manifest := ModuleManifest{FormatVersion: 2, ID: "fls-go", Architecture: "aarch64", Version: native.Manifest.Version, Commit: native.Manifest.Commit, BuildTime: native.Manifest.BuildTime, Files: make(map[string]manager.File)}
	manifest.NativePackage, manifest.LinuxPackage = native.Archive.Root+".tar.gz", linux.Archive.Root+".tar.gz"
	stamp, _ := time.Parse(time.RFC3339, manifest.BuildTime)
	for _, pkg := range []manager.Package{native, linux} {
		file, err := os.OpenFile(filepath.Join(stage, pkg.Archive.Root+".tar.gz"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return result, err
		}
		writeErr := releasearchive.Write(file, pkg.Archive, "tar.gz", stamp.Unix())
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return result, err
		}
	}
	file, err := os.OpenFile(filepath.Join(stage, "runtime.tar.gz"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return result, err
	}
	runtimeFile, copyErr := copyModuleFile(ctx, options.Archive, file, maxRuntimeArchiveSize)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return result, err
	}
	if runtimeFile.SHA256 != options.ArchiveSHA256 {
		return result, errors.New("runtime archive SHA256 mismatch")
	}
	result.Stage = "runtime"
	if _, err := UnpackRuntime(ctx, filepath.Join(stage, "runtime.tar.gz"), filepath.Join(stage, "source"), "aarch64", options.ArchiveSHA256); err != nil {
		return result, err
	}
	manifest.RuntimeSHA256, err = verifiedRuntimeDigest(stage, "source", "aarch64")
	if err != nil {
		return result, err
	}
	files := moduleTemplates(manifest)
	files["fls-goctl"] = native.Archive.Files["fls-goctl"].Data
	for name, data := range files {
		path := filepath.Join(stage, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return result, err
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			return result, err
		}
	}
	for _, name := range moduleNames(manifest) {
		metadata, err := copyModuleFile(ctx, filepath.Join(stage, name), io.Discard, moduleFileLimit(name))
		if err != nil {
			return result, err
		}
		metadata.Mode = uint32(moduleMode(name))
		manifest.Files[name] = metadata
	}
	if err := validateModuleManifest(manifest); err != nil {
		return result, err
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return result, err
	}
	if err := os.WriteFile(filepath.Join(stage, "module.json"), append(data, '\n'), 0600); err != nil {
		return result, err
	}
	result.Stage = "archive"
	temporary, err := os.CreateTemp(filepath.Dir(options.Destination), ".module-zip-")
	if err != nil {
		return result, err
	}
	defer parent.Remove(filepath.Base(temporary.Name()))
	digest := sha256.New()
	writer := zip.NewWriter(&runtimeArchiveWriter{ctx, io.MultiWriter(temporary, digest), maxModuleSize})
	writeErr := writeModuleZIP(ctx, writer, stage, manifest, stamp)
	err = errors.Join(writeErr, writer.Close(), temporary.Sync(), temporary.Close())
	if err != nil {
		return result, err
	}
	result.SHA256, result.Version = hex.EncodeToString(digest.Sum(nil)), manifest.Version
	verified, err := InspectModule(ctx, temporary.Name())
	if err != nil || verified.State != "verified" || verified.SHA256 != result.SHA256 {
		return result, errors.Join(errors.New("new module ZIP failed complete self-inspection"), err)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := renameRuntimeNoReplace(parent, filepath.Base(temporary.Name()), filepath.Base(options.Destination)); err != nil {
		return result, err
	}
	result.State = "unknown"
	if err := platform.SyncDirectory(parent); err != nil {
		return result, err
	}
	result.State = "packed"
	return result, nil
}

func writeModuleZIP(ctx context.Context, writer *zip.Writer, stage string, manifest ModuleManifest, stamp time.Time) error {
	names := append(moduleNames(manifest), "module.json")
	sort.Strings(names)
	for _, name := range names {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: stamp}
		if strings.HasSuffix(name, ".tar.gz") {
			header.Method = zip.Store
		}
		header.SetMode(moduleMode(name))
		member, err := writer.CreateHeader(header)
		if err != nil {
			return err
		}
		if _, err := copyModuleFile(ctx, filepath.Join(stage, name), member, moduleFileLimit(name)); err != nil {
			return err
		}
	}
	return nil
}

func validModuleZIPName(name string) bool {
	if name == moduleUpdateBinary || name == moduleUpdaterScript {
		return true
	}
	return name != "" && filepath.Base(name) == name && !strings.ContainsAny(name, "/\\:\x00\r\n")
}

func extractModuleZIP(ctx context.Context, archive, stage string) (ModuleManifest, string, error) {
	metadata, err := copyModuleFile(ctx, archive, io.Discard, maxModuleSize)
	if err != nil {
		return ModuleManifest{}, "", err
	}
	file, err := os.Open(archive)
	if err != nil {
		return ModuleManifest{}, "", err
	}
	defer file.Close()
	reader, err := zip.NewReader(file, metadata.Size)
	if err != nil {
		return ModuleManifest{}, "", err
	}
	if len(reader.File) != 12 {
		return ModuleManifest{}, "", errors.New("module ZIP member count mismatch")
	}
	entries := make(map[string]*zip.File)
	for _, entry := range reader.File {
		if !validModuleZIPName(entry.Name) || entries[entry.Name] != nil {
			return ModuleManifest{}, "", errors.New("unsafe or duplicate module ZIP member")
		}
		if !entry.Mode().IsRegular() || entry.Mode() != moduleMode(entry.Name) || entry.Flags&1 != 0 || entry.Method != zip.Store && entry.Method != zip.Deflate || entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > uint64(moduleFileLimit(entry.Name)) {
			return ModuleManifest{}, "", errors.New("unsupported module ZIP member metadata")
		}
		entries[entry.Name] = entry
	}
	manifestEntry := entries["module.json"]
	if manifestEntry == nil {
		return ModuleManifest{}, "", errors.New("module manifest missing")
	}
	input, err := manifestEntry.Open()
	if err != nil {
		return ModuleManifest{}, "", err
	}
	data, readErr := io.ReadAll(io.LimitReader(runtimeArchiveReader{ctx, input}, (1<<20)+1))
	if err := errors.Join(readErr, input.Close()); err != nil {
		return ModuleManifest{}, "", err
	}
	var manifest ModuleManifest
	if err := decodeJSON(data, &manifest); err != nil {
		return ModuleManifest{}, "", err
	}
	if err := validateModuleManifest(manifest); err != nil {
		return ModuleManifest{}, "", err
	}
	for _, name := range append(moduleNames(manifest), "module.json") {
		entry := entries[name]
		if entry == nil {
			return ModuleManifest{}, "", errors.New("module ZIP layout mismatch")
		}
		if name != "module.json" && entry.UncompressedSize64 != uint64(manifest.Files[name].Size) {
			return ModuleManifest{}, "", errors.New("module ZIP size mismatch")
		}
		input, err := entry.Open()
		if err != nil {
			return ModuleManifest{}, "", err
		}
		path := filepath.Join(stage, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			input.Close()
			return ModuleManifest{}, "", err
		}
		output, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			input.Close()
			return ModuleManifest{}, "", err
		}
		digest := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(output, digest), io.LimitReader(runtimeArchiveReader{ctx, input}, moduleFileLimit(name)+1))
		if err := errors.Join(copyErr, input.Close(), output.Close()); err != nil {
			return ModuleManifest{}, "", err
		}
		if n != int64(entry.UncompressedSize64) || name != "module.json" && hex.EncodeToString(digest.Sum(nil)) != manifest.Files[name].SHA256 || name == "module.json" && hex.EncodeToString(digest.Sum(nil)) != moduleDigest(data) {
			return ModuleManifest{}, "", errors.New("module ZIP payload digest mismatch")
		}
	}
	after, err := copyModuleFile(ctx, archive, io.Discard, maxModuleSize)
	if err != nil {
		return ModuleManifest{}, "", err
	}
	if after.Size != metadata.Size || after.SHA256 != metadata.SHA256 {
		return ModuleManifest{}, "", errors.New("module ZIP changed during extraction")
	}
	return manifest, metadata.SHA256, nil
}

func InspectModule(ctx context.Context, archive string) (result ModuleResult, resultErr error) {
	result.Stage = "bundle"
	defer func() { finishModuleResult(&result, resultErr) }()
	stage, err := os.MkdirTemp("", "fls-module-inspect-")
	if err != nil {
		return result, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(stage)) }()
	manifest, digest, err := extractModuleZIP(ctx, archive, stage)
	if err != nil {
		return result, err
	}
	result.SHA256, result.Version, result.Stage = digest, manifest.Version, "payloads"
	if err := verifyModuleStage(ctx, stage, manifest); err != nil {
		return result, err
	}
	result.State = "verified"
	return result, nil
}
