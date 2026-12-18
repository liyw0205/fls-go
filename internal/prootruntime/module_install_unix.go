//go:build linux || android

package prootruntime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"fls-go/internal/platform"
)

type moduleReceipt struct {
	FormatVersion   int    `json:"format_version"`
	Root            string `json:"root"`
	BundleSHA256    string `json:"bundle_sha256"`
	ManifestSHA256  string `json:"manifest_sha256"`
	BootstrapSHA256 string `json:"bootstrap_sha256"`
	ExpectedSHA256  string `json:"expected_deployment_sha256"`
	Listen          string `json:"listen"`
}

func runningModuleBootstrap(ctx context.Context, expected string) error {
	// Read the executing inode, not a replaceable pathname returned by Executable.
	file, err := os.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	defer file.Close()
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(runtimeArchiveReader{ctx, file}, (128<<20)+1))
	if err != nil {
		return err
	}
	if n > 128<<20 || hex.EncodeToString(digest.Sum(nil)) != expected {
		return errors.New("executing bootstrap does not belong to this module")
	}
	return nil
}

func publishModuleFile(root *os.Root, name string, data []byte, mode os.FileMode) error {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	temporary := ".module-file-" + hex.EncodeToString(id)
	file, err := root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer root.Remove(temporary)
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := root.Rename(temporary, name); err != nil {
		return err
	}
	return platform.SyncDirectory(root)
}

func InstallModule(ctx context.Context, options ModuleOptions) (result ModuleResult, resultErr error) {
	result.Stage = "bundle"
	defer func() { finishModuleResult(&result, resultErr) }()
	if runtime.GOARCH != "arm64" {
		return result, ErrUnsupported
	}
	if options.ExpectedSHA256 != "current" && options.ExpectedSHA256 != "none" && !validSHA256(options.ExpectedSHA256) {
		return result, ErrArguments
	}
	if err := runtimeRoot(options.Root); err != nil {
		return result, err
	}
	if within(options.Root, options.ModuleDir) || within(options.ModuleDir, options.Root) {
		return result, errors.New("module directory and independent root must not overlap")
	}
	if err := verifyPrivateDirectory(options.ModuleDir); err != nil {
		return result, err
	}
	lock, err := platform.AcquireLock(filepath.Join(options.ModuleDir, ".module.lock"))
	if err != nil {
		return result, err
	}
	defer lock.Close()
	root, err := os.OpenRoot(options.ModuleDir)
	if err != nil {
		return result, err
	}
	defer root.Close()
	stage, err := os.MkdirTemp(options.ModuleDir, ".module-install-")
	if err != nil {
		return result, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(stage)) }()
	manifest, digest, err := extractModuleZIP(ctx, options.Archive, stage)
	if err != nil {
		return result, err
	}
	result.SHA256, result.Version, result.Stage = digest, manifest.Version, "payloads"
	if err := verifyModuleStage(ctx, stage, manifest); err != nil {
		return result, err
	}
	if err := runningModuleBootstrap(ctx, manifest.Files["fls-goctl"].SHA256); err != nil {
		return result, err
	}
	if err := lock.Verify(root, ".module.lock"); err != nil {
		return result, err
	}
	manifestBytes, err := moduleRead(filepath.Join(stage, "module.json"), 1<<20)
	if err != nil {
		return result, err
	}
	receipt := moduleReceipt{FormatVersion: 1, Root: options.Root, BundleSHA256: digest, ManifestSHA256: moduleDigest(manifestBytes), BootstrapSHA256: manifest.Files["fls-goctl"].SHA256, ExpectedSHA256: options.ExpectedSHA256, Listen: options.Listen}
	var pending moduleReceipt
	pendingErr := readPrivateJSON(root, ".module-pending.json", 4096, &pending)
	if pendingErr == nil {
		if pending.FormatVersion != 1 || pending.Root != receipt.Root || pending.BundleSHA256 != receipt.BundleSHA256 || pending.ManifestSHA256 != receipt.ManifestSHA256 || pending.BootstrapSHA256 != receipt.BootstrapSHA256 || pending.Listen != receipt.Listen || pending.ExpectedSHA256 != "none" && !validSHA256(pending.ExpectedSHA256) || options.ExpectedSHA256 != "current" && options.ExpectedSHA256 != pending.ExpectedSHA256 {
			return result, errors.New("another module installation is pending; preserve its original bundle and expectation")
		}
		receipt.ExpectedSHA256 = pending.ExpectedSHA256
	} else if !errors.Is(pendingErr, os.ErrNotExist) {
		return result, pendingErr
	} else {
		if receipt.ExpectedSHA256 == "current" {
			selection, err := readDeploymentAt(options.Root)
			receipt.ExpectedSHA256 = "none"
			if err == nil {
				receipt.ExpectedSHA256 = selection.Current.SHA256
			} else if !errors.Is(err, os.ErrNotExist) {
				return result, err
			}
		}
		data, _ := json.Marshal(receipt)
		if err := publishModuleFile(root, ".module-pending.json", data, 0600); err != nil {
			result.State = "unknown"
			return result, err
		}
	}
	result.Stage = "deployment"
	deployment, err := InstallDeployment(ctx, DeploymentOptions{Root: options.Root, SourceDir: filepath.Join(stage, "source"), Archive: filepath.Join(stage, manifest.LinuxPackage), Checksums: filepath.Join(stage, "SHA256SUMS"), ExpectedSHA256: receipt.ExpectedSHA256, Listen: options.Listen})
	result.Deployment = &deployment
	if err != nil {
		result.State = deployment.State
		return result, err
	}
	result.State, result.Stage = "unknown", "module_publish"
	for _, name := range []string{"module.json", "module.prop", "fls-goctl", "customize.sh", "service.sh", "action.sh", "uninstall.sh"} {
		data, err := moduleRead(filepath.Join(stage, name), moduleFileLimit(name))
		if err != nil {
			return result, err
		}
		if err := publishModuleFile(root, name, data, moduleMode(name)); err != nil {
			return result, err
		}
	}
	data, _ := json.Marshal(receipt)
	if err := publishModuleFile(root, ".module-installed.json", data, 0600); err != nil {
		return result, err
	}
	if err := root.Remove(".module-pending.json"); err != nil {
		return result, err
	}
	if err := platform.SyncDirectory(root); err != nil {
		return result, err
	}
	result.State = "installed"
	return result, nil
}

// ModuleRoot binds lifecycle commands to a confirmed installation, not a shell path.
func ModuleRoot(ctx context.Context, directory string) (string, error) {
	return moduleRoot(ctx, directory, false)
}

func ModuleStatus(ctx context.Context, directory string) (result ModuleResult, resultErr error) {
	defer func() { finishModuleResult(&result, resultErr) }()
	root, err := ModuleRoot(ctx, directory)
	if err != nil {
		return result, err
	}
	supervisor, err := Control(ctx, root, "status", "")
	result.Supervisor = &supervisor
	if err != nil {
		result.State = supervisor.State
		return result, err
	}
	if supervisor.State == "starting" || supervisor.State == "running" || supervisor.State == "stopping" {
		// The supervisor owns the maintenance lock; query its original state instead.
		selection, err := readDeploymentAt(root)
		if err != nil {
			return result, err
		}
		result.State = supervisor.State
		result.Deployment = &DeploymentResult{State: "selected", Selection: &selection}
		return result, nil
	}
	deployment, err := DeploymentStatus(root)
	result.State, result.Deployment = deployment.State, &deployment
	return result, err
}

func ModuleStop(ctx context.Context, directory string) (Result, error) {
	root, err := moduleRoot(ctx, directory, true)
	if err != nil {
		return Result{}, err
	}
	return StopCurrent(ctx, root)
}

func moduleRoot(ctx context.Context, directory string, allowPending bool) (string, error) {
	if err := verifyPrivateDirectory(directory); err != nil {
		return "", err
	}
	lock, err := platform.AcquireLock(filepath.Join(directory, ".module.lock"))
	if err != nil {
		return "", err
	}
	defer lock.Close()
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", err
	}
	defer root.Close()
	var receipt moduleReceipt
	name := ".module-installed.json"
	if _, err := root.Lstat(".module-pending.json"); !errors.Is(err, os.ErrNotExist) {
		if !allowPending {
			return "", errors.New("module installation is pending; explicit original-bundle retry is required")
		}
		name = ".module-pending.json"
	}
	if err := readPrivateJSON(root, name, 4096, &receipt); err != nil {
		return "", err
	}
	if receipt.FormatVersion != 1 || !validSHA256(receipt.BundleSHA256) || !validSHA256(receipt.ManifestSHA256) || !validSHA256(receipt.BootstrapSHA256) || runtimeRoot(receipt.Root) != nil || within(receipt.Root, directory) || within(directory, receipt.Root) {
		return "", errors.New("invalid module installation receipt")
	}
	if err := runningModuleBootstrap(ctx, receipt.BootstrapSHA256); err != nil {
		return "", err
	}
	if name == ".module-pending.json" {
		return receipt.Root, nil
	}
	data, err := moduleRead(filepath.Join(directory, "module.json"), 1<<20)
	if err != nil || moduleDigest(data) != receipt.ManifestSHA256 {
		return "", errors.New("installed module manifest changed")
	}
	var manifest ModuleManifest
	if err := decodeJSON(data, &manifest); err != nil {
		return "", err
	}
	if err := validateModuleManifest(manifest); err != nil {
		return "", err
	}
	if manifest.Files["fls-goctl"].SHA256 != receipt.BootstrapSHA256 {
		return "", errors.New("installed module bootstrap identity changed")
	}
	return receipt.Root, nil
}
