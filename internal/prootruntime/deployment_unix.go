//go:build linux || android

package prootruntime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"fls-go/internal/platform"
)

const deploymentFile = "deployment.json"

func deploymentSHA(value Deployment) string {
	value.SHA256 = ""
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validateDeployment(value Deployment) error {
	host, port, err := net.SplitHostPort(value.Listen)
	number, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || number < 1 || number > 65535 || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("deployment must use a numeric loopback address")
	}
	if !strings.HasPrefix(value.Program, "fls-go_") || filepath.Base(value.Program) != value.Program || strings.ContainsAny(value.Program, "\\:\x00\r\n") ||
		!validSHA256(value.ProgramSHA256) || !validSHA256(value.RuntimeSHA256) || value.SHA256 != deploymentSHA(value) {
		return errors.New("invalid deployment identity")
	}
	return nil
}

func readPrivateJSON(root *os.Root, name string, maximum int64, target any) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() <= 0 || info.Size() > maximum || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return fmt.Errorf("invalid private state file: %s", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return errors.New("deployment state changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil || int64(len(data)) != info.Size() {
		return errors.New("deployment state changed while reading")
	}
	return decodeJSON(data, target)
}

func readDeployment(root *os.Root) (DeploymentSelection, error) {
	var selection DeploymentSelection
	if err := readPrivateJSON(root, deploymentFile, 16*1024, &selection); err != nil {
		return selection, err
	}
	if selection.FormatVersion != 1 {
		return selection, errors.New("unsupported deployment selection version")
	}
	if err := validateDeployment(selection.Current); err != nil {
		return selection, err
	}
	if selection.Previous != nil {
		if err := validateDeployment(*selection.Previous); err != nil {
			return selection, err
		}
		if selection.Previous.SHA256 == selection.Current.SHA256 {
			return selection, errors.New("duplicate deployment selection slots")
		}
	}
	return selection, nil
}

func writeDeployment(root *os.Root, selection DeploymentSelection) error {
	data, err := json.Marshal(selection)
	if err != nil {
		return err
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	name := ".deployment-" + hex.EncodeToString(id)
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(name)
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := root.Rename(name, deploymentFile); err != nil {
		return err
	}
	return platform.SyncDirectory(root)
}

func openDeploymentState(path string) (*os.Root, error) {
	if err := runtimeRoot(path); err != nil {
		return nil, err
	}
	directory := filepath.Join(path, "control")
	if err := verifyPrivateDirectory(directory); err != nil {
		return nil, err
	}
	return os.OpenRoot(directory)
}

func programManifestSHA(program string) (string, error) {
	path := filepath.Join(program, "fls-go")
	if runtime.GOOS == "windows" {
		path = filepath.Join(program, "fls-go.exe")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 1024*1024 {
		return "", errors.New("invalid program manifest file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return "", errors.New("program manifest changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 1024*1024+1))
	if err != nil || int64(len(data)) != info.Size() {
		return "", errors.New("program manifest changed while reading")
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func deploymentConfig(path string, value Deployment) Config {
	return Config{Root: path, RuntimeDir: filepath.Join(path, "runtime"), ProgramDir: filepath.Join(path, "programs", value.Program), Listen: value.Listen}
}

func verifyDeploymentProgram(path string, value Deployment) error {
	config := deploymentConfig(path, value)
	if _, _, err := config.Process(nil); err != nil {
		return err
	}
	digest, err := programManifestSHA(config.ProgramDir)
	if err != nil {
		return err
	}
	if digest != value.ProgramSHA256 {
		return errors.New("selected program manifest changed")
	}
	return nil
}

func verifySelectedRuntime(path string, root *os.Root, value Deployment, architecture string) error {
	inventory, err := runtimeInventory(path, root, architecture)
	if err != nil {
		return err
	}
	if inventory.RecoveryRequired {
		return errors.New("runtime recovery is required before selecting or starting a deployment")
	}
	if inventory.RuntimeSHA256 != value.RuntimeSHA256 {
		return errors.New("selected runtime differs from the active slot; resume selection or restore the original deployment")
	}
	return nil
}

// SelectDeployment commits a verified program/runtime pair after preparation.
// "none" explicitly binds a first selection to an unselected installation.
func SelectDeployment(path, program, runtimeSHA, expectedSHA, listen string) (DeploymentResult, error) {
	if expectedSHA != "none" && !validSHA256(expectedSHA) || !validSHA256(runtimeSHA) {
		return DeploymentResult{}, ErrArguments
	}
	architecture, ok := runtimeArchitecture()
	if !ok {
		return DeploymentResult{}, ErrUnsupported
	}
	if err := runtimeRoot(path); err != nil {
		return DeploymentResult{}, err
	}
	if err := checkedPath(program); err != nil {
		return DeploymentResult{}, err
	}
	if filepath.Dir(program) != filepath.Join(path, "programs") {
		return DeploymentResult{}, errors.New("selected program must be a prepared child of the independent programs directory")
	}
	root, closeRoot, err := openInactiveRuntimeRoot(path)
	if err != nil {
		return DeploymentResult{}, err
	}
	defer closeRoot()
	state, err := openDeploymentState(path)
	if err != nil {
		return DeploymentResult{}, err
	}
	defer state.Close()
	selection, readErr := readDeployment(state)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return DeploymentResult{}, readErr
	}
	digest, err := programManifestSHA(program)
	if err != nil {
		return DeploymentResult{}, err
	}
	wanted := Deployment{Program: filepath.Base(program), ProgramSHA256: digest, RuntimeSHA256: runtimeSHA, Listen: listen}
	wanted.SHA256 = deploymentSHA(wanted)
	if err := validateDeployment(wanted); err != nil {
		return DeploymentResult{}, err
	}
	if err := verifyDeploymentProgram(path, wanted); err != nil {
		return DeploymentResult{}, err
	}
	if err := verifySelectedRuntime(path, root, wanted, architecture); err != nil {
		return DeploymentResult{}, err
	}
	return selectDeployment(state, selection, readErr, wanted, expectedSHA)
}

func selectDeployment(state *os.Root, selection DeploymentSelection, readErr error, wanted Deployment, expectedSHA string) (DeploymentResult, error) {
	if err := checkDeploymentExpectation(selection, readErr, wanted, expectedSHA); err != nil {
		return DeploymentResult{}, err
	}
	if readErr == nil && selection.Current.SHA256 == wanted.SHA256 {
		result := DeploymentResult{State: "selected", Selection: &selection}
		if err := platform.SyncDirectory(state); err != nil {
			result.State, result.Error = "unknown", errorMessage(err)
			return result, err
		}
		return result, nil
	}
	if readErr == nil {
		previous := selection.Current
		selection.Previous = &previous
	}
	selection.FormatVersion, selection.Current = 1, wanted
	result := DeploymentResult{State: "selected", Selection: &selection}
	if err := writeDeployment(state, selection); err != nil {
		result.State, result.Error = "unknown", errorMessage(err)
		return result, err
	}
	return result, nil
}

func checkDeploymentExpectation(selection DeploymentSelection, readErr error, wanted Deployment, expectedSHA string) error {
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if readErr == nil && selection.Current.SHA256 == wanted.SHA256 {
		return nil
	}
	if errors.Is(readErr, os.ErrNotExist) && expectedSHA != "none" || readErr == nil && selection.Current.SHA256 != expectedSHA {
		return errors.New("deployment selection changed; no selection was replaced")
	}
	return nil
}

// DeploymentStatus checks a stopped installation without changing its selection.
func DeploymentStatus(path string) (DeploymentResult, error) {
	architecture, ok := runtimeArchitecture()
	if !ok {
		return DeploymentResult{}, ErrUnsupported
	}
	if err := runtimeRoot(path); err != nil {
		return DeploymentResult{}, err
	}
	root, closeRoot, err := openInactiveRuntimeRoot(path)
	if err != nil {
		return DeploymentResult{}, err
	}
	defer closeRoot()
	state, err := openDeploymentState(path)
	if err != nil {
		return DeploymentResult{}, err
	}
	defer state.Close()
	selection, err := readDeployment(state)
	if err != nil {
		return DeploymentResult{}, err
	}
	result := DeploymentResult{State: "ready", Selection: &selection}
	if err := errors.Join(verifySelectedRuntime(path, root, selection.Current, architecture), verifyDeploymentProgram(path, selection.Current)); err != nil {
		result.State, result.Error = "repair_required", errorMessage(err)
		return result, err
	}
	return result, nil
}

// RestoreDeployment binds retries to the requested pair, not a slot position.
// The runtime exchange and selection publication share one supervisor lock.
func RestoreDeployment(path, targetSHA string) (DeploymentResult, error) {
	if !validSHA256(targetSHA) {
		return DeploymentResult{}, ErrArguments
	}
	if err := runtimeRoot(path); err != nil {
		return DeploymentResult{}, err
	}
	architecture, ok := runtimeArchitecture()
	if !ok {
		return DeploymentResult{}, ErrUnsupported
	}
	root, closeRoot, err := openInactiveRuntimeRoot(path)
	if err != nil {
		return DeploymentResult{}, err
	}
	defer closeRoot()
	state, err := openDeploymentState(path)
	if err != nil {
		return DeploymentResult{}, err
	}
	defer state.Close()
	selection, err := readDeployment(state)
	if err != nil {
		return DeploymentResult{}, err
	}
	target := selection.Current
	if target.SHA256 != targetSHA {
		if selection.Previous == nil || selection.Previous.SHA256 != targetSHA {
			return DeploymentResult{}, errors.New("requested deployment is not in either selection slot")
		}
		target = *selection.Previous
	}
	if err := verifyDeploymentProgram(path, target); err != nil {
		return DeploymentResult{}, err
	}
	if _, err := restoreRuntimeLocked(path, architecture, target.RuntimeSHA256, root); err != nil {
		return DeploymentResult{State: "repair_required", Selection: &selection, Error: errorMessage(err)}, err
	}
	if target.SHA256 != selection.Current.SHA256 {
		previous := selection.Current
		selection.Current, selection.Previous = target, &previous
	}
	result := DeploymentResult{State: "restored", Selection: &selection}
	if err := writeDeployment(state, selection); err != nil {
		result.State, result.Error = "unknown", errorMessage(err)
		return result, err
	}
	return result, nil
}

func SuperviseDeployment(ctx context.Context, path string, output *os.File) (Result, error) {
	architecture, ok := runtimeArchitecture()
	if !ok {
		return Result{}, ErrUnsupported
	}
	state, err := openDeploymentState(path)
	if err != nil {
		return Result{}, err
	}
	selection, err := readDeployment(state)
	state.Close()
	if err != nil {
		return Result{}, err
	}
	return supervise(ctx, path, selection.Current.Listen, func() (platform.ProcessSpec, string, error) {
		state, err := openDeploymentState(path)
		if err != nil {
			return platform.ProcessSpec{}, "", err
		}
		current, err := readDeployment(state)
		state.Close()
		if err != nil {
			return platform.ProcessSpec{}, "", err
		}
		if current.Current.SHA256 != selection.Current.SHA256 {
			return platform.ProcessSpec{}, "", errors.New("deployment changed while acquiring supervisor ownership; retry the selected start")
		}
		root, err := os.OpenRoot(path)
		if err != nil {
			return platform.ProcessSpec{}, "", err
		}
		defer root.Close()
		if err := verifySelectedRuntime(path, root, current.Current, architecture); err != nil {
			return platform.ProcessSpec{}, "", err
		}
		if err := verifyDeploymentProgram(path, current.Current); err != nil {
			return platform.ProcessSpec{}, "", err
		}
		return deploymentConfig(path, current.Current).Process(output)
	})
}
