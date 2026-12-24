//go:build linux || android

package prootruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"fls-go/internal/manager"
	"fls-go/internal/platform"
)

func readDeploymentAt(path string) (DeploymentSelection, error) {
	state, err := openDeploymentState(path)
	if err != nil {
		return DeploymentSelection{}, err
	}
	defer state.Close()
	return readDeployment(state)
}

// InstallDeployment validates before stopping, then keeps supervisor ownership
// through preparation and selection. It never starts or automatically rolls back.
func InstallDeployment(ctx context.Context, options DeploymentOptions) (result DeploymentResult, resultErr error) {
	result.Stage = "preflight"
	defer func() {
		if resultErr != nil {
			if result.State == "" {
				result.State = "failed"
			}
			result.Error = errorMessage(resultErr)
		}
	}()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if options.ExpectedSHA256 != "current" && options.ExpectedSHA256 != "none" && !validSHA256(options.ExpectedSHA256) {
		return result, ErrArguments
	}
	architecture, ok := runtimeArchitecture()
	if !ok {
		return result, ErrUnsupported
	}
	if err := runtimeRoot(options.Root); err != nil {
		return result, err
	}
	if err := checkedPath(options.SourceDir); err != nil {
		return result, err
	}
	if within(options.Root, options.SourceDir) || within(options.SourceDir, options.Root) {
		return result, errors.New("runtime source and install root must not overlap")
	}
	runtimeSHA, err := verifiedRuntimeDigest(filepath.Dir(options.SourceDir), filepath.Base(options.SourceDir), architecture)
	if err != nil {
		return result, err
	}
	pkg, err := manager.ReadPackage(options.PackageDir, options.Archive, options.Checksums, "linux_"+runtime.GOARCH)
	if err != nil {
		return result, err
	}
	binKey := "fls-go"
	if pkg.Manifest.Platform.OS == "windows" {
		binKey = "fls-go.exe"
	}
	manifestSHA := sha256.Sum256(pkg.Archive.Files[binKey].Data)
	wanted := Deployment{Program: pkg.Archive.Root, ProgramSHA256: hex.EncodeToString(manifestSHA[:]), RuntimeSHA256: runtimeSHA, Listen: options.Listen}
	observed, err := Control(ctx, options.Root, "status", "")
	if err != nil {
		return result, err
	}
	selection, readErr := readDeploymentAt(options.Root)
	if readErr == nil {
		result.Selection = &selection
	}
	if wanted.Listen == "" {
		wanted.Listen = "127.0.0.1:5700"
		if readErr == nil {
			wanted.Listen = selection.Current.Listen
		}
	}
	wanted.SHA256 = deploymentSHA(wanted)
	if err := validateDeployment(wanted); err != nil {
		return result, err
	}
	expected := options.ExpectedSHA256
	if expected == "current" {
		expected = "none"
		if readErr == nil {
			expected = selection.Current.SHA256
		}
	}
	if err := checkDeploymentExpectation(selection, readErr, wanted, expected); err != nil {
		return result, err
	}
	if _, err := preparedProgramMatches(options.Root, wanted); err != nil {
		return result, err
	}
	result.Stage = "stop"
	stopContext, cancel := context.WithTimeout(ctx, 30*time.Second)
	stopped, err := stopObservedInstance(stopContext, options.Root, observed)
	cancel()
	if err != nil {
		return result, err
	}
	if err := privateDirectory(options.Root); err != nil {
		return result, err
	}
	result.Stage = "ownership"
	waitContext, cancel := context.WithTimeout(ctx, 5*time.Second)
	root, closeRoot, err := waitInactiveRuntimeRoot(waitContext, options.Root, stopped.InstanceID)
	cancel()
	if err != nil {
		return result, err
	}
	defer closeRoot()
	return installDeploymentLocked(ctx, options, architecture, pkg, wanted, expected, root)
}

func waitInactiveRuntimeRoot(ctx context.Context, path, instance string) (*os.Root, func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		root, closeRoot, err := openInactiveRuntimeRoot(path)
		if err == nil {
			state, stateErr := openDeploymentState(path)
			if stateErr == nil {
				var last Result
				last, stateErr = readState(state)
				state.Close()
				if stateErr == nil && last.InstanceID == instance || errors.Is(stateErr, os.ErrNotExist) && instance == "" {
					return root, closeRoot, nil
				}
			}
			closeRoot()
			return nil, nil, errors.New("runtime instance changed after stop; no installation was applied")
		}
		if !errors.Is(err, platform.ErrBusy) {
			return nil, nil, err
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// A same-name package is reusable only after full package and executable checks.
func preparedProgramMatches(path string, wanted Deployment) (bool, error) {
	directory := deploymentConfig(path, wanted).ProgramDir
	if err := checkedPath(directory); err != nil {
		return false, err
	}
	if _, err := os.Lstat(directory); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	for _, name := range []string{"fls-go"} {
		if err := executable(filepath.Join(directory, name)); err != nil {
			return false, err
		}
	}
	if _, err := manager.ReadPackage(directory, "", "", "linux_"+runtime.GOARCH); err != nil {
		return false, fmt.Errorf("existing program package is not reusable: %w", err)
	}
	digest, err := programManifestSHA(directory)
	if err != nil {
		return false, err
	}
	if digest != wanted.ProgramSHA256 {
		return false, errors.New("same-name program differs from the requested package; no files were replaced")
	}
	return true, nil
}

func deploymentRuntimeAction(path, architecture string, root *os.Root, selection DeploymentSelection, selected bool, wanted Deployment) (string, error) {
	if _, err := root.Lstat("runtime"); errors.Is(err, os.ErrNotExist) {
		if selected {
			return "", errors.New("selected runtime is missing; explicit recovery is required")
		}
		if _, err := root.Lstat("runtime.previous"); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("an orphan previous runtime exists; explicit recovery is required")
		}
		return "install", nil
	} else if err != nil {
		return "", err
	}
	inventory, err := runtimeInventory(path, root, architecture)
	if err != nil {
		return "", err
	}
	if selected && inventory.RuntimeSHA256 != selection.Current.RuntimeSHA256 && inventory.RuntimeSHA256 != wanted.RuntimeSHA256 {
		return "", errors.New("active runtime belongs to neither the original nor requested deployment")
	}
	if inventory.RuntimeSHA256 == wanted.RuntimeSHA256 {
		return "unchanged", nil
	}
	if !selected {
		return "", errors.New("unselected runtime differs from the requested source; explicit recovery is required")
	}
	if inventory.PreviousSHA256 != "" {
		return "", errors.New("a previous runtime is retained; restore or explicitly discard it before another upgrade")
	}
	return "upgrade", nil
}

func installDeploymentLocked(ctx context.Context, options DeploymentOptions, architecture string, pkg manager.Package, wanted Deployment, expected string, root *os.Root) (result DeploymentResult, resultErr error) {
	result.Stage = "selection_check"
	defer func() {
		if resultErr != nil {
			if result.State == "" {
				result.State = "failed"
			}
			result.Error = errorMessage(resultErr)
		}
	}()
	state, err := openDeploymentState(options.Root)
	if err != nil {
		return result, err
	}
	defer state.Close()
	selection, readErr := readDeployment(state)
	if readErr == nil {
		result.Selection = &selection
	}
	if err := checkDeploymentExpectation(selection, readErr, wanted, expected); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Stage, result.State = "runtime_recovery", "unknown"
	if err := recoverRuntimeUpdate(options.Root, root, architecture); err != nil {
		return result, err
	}
	action, err := deploymentRuntimeAction(options.Root, architecture, root, selection, readErr == nil, wanted)
	if err != nil {
		return result, err
	}
	result.Stage = "program"
	present, err := preparedProgramMatches(options.Root, wanted)
	if err != nil {
		return result, err
	}
	if !present {
		if _, err := preparePackageLocked(options.Root, pkg); err != nil {
			return result, err
		}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Stage = "runtime"
	switch action {
	case "install":
		_, err = installRuntimeLocked(options.Root, options.SourceDir, architecture, root)
	case "upgrade":
		_, err = upgradeRuntimeLocked(options.Root, options.SourceDir, architecture, root)
	}
	if err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Stage = "verify"
	if err := verifySelectedRuntime(options.Root, root, wanted, architecture); err != nil {
		return result, err
	}
	if err := verifyDeploymentProgram(options.Root, wanted); err != nil {
		return result, err
	}
	programs, err := os.OpenRoot(filepath.Join(options.Root, "programs"))
	if err != nil {
		return result, err
	}
	err = platform.SyncDirectory(programs)
	programs.Close()
	if err != nil {
		return result, err
	}
	// A retry must also make an earlier runtime rename durable before selection.
	if err := platform.SyncDirectory(root); err != nil {
		return result, err
	}
	result, err = selectDeployment(state, selection, readErr, wanted, expected)
	result.Stage = "select"
	if err == nil {
		result.State = "installed"
	}
	return result, err
}
