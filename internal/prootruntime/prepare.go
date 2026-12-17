package prootruntime

import (
	"runtime"

	"fls-go/internal/manager"
)

type Prepared struct {
	State      string `json:"state"`
	Version    string `json:"version,omitempty"`
	ProgramDir string `json:"program_dir,omitempty"`
	Error      string `json:"error,omitempty"`
}

type RuntimeInstallation struct {
	State              string `json:"state"`
	Architecture       string `json:"architecture,omitempty"`
	RuntimeDir         string `json:"runtime_dir,omitempty"`
	PreviousRuntimeDir string `json:"previous_runtime_dir,omitempty"`
	RuntimeSHA256      string `json:"runtime_sha256,omitempty"`
	PreviousSHA256     string `json:"previous_runtime_sha256,omitempty"`
	RecoveryRequired   bool   `json:"recovery_required,omitempty"`
	Error              string `json:"error,omitempty"`
}

// Prepare publishes a verified Linux package without selecting it or starting
// a runtime. Existing programs and the independent data root are never replaced.
func Prepare(root, packageDir, archive, checksums string) (Prepared, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return Prepared{}, ErrUnsupported
	}
	if err := runtimeRoot(root); err != nil {
		return Prepared{}, err
	}
	pkg, err := manager.ReadPackage(packageDir, archive, checksums, "linux_"+runtime.GOARCH)
	if err != nil {
		return Prepared{}, err
	}
	return preparePackage(root, pkg)
}

// InstallRuntime atomically installs a preassembled runtime without replacing
// an existing runtime or changing program and data directories.
func InstallRuntime(root, sourceDir string) (RuntimeInstallation, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return RuntimeInstallation{}, ErrUnsupported
	}
	if err := runtimeRoot(root); err != nil {
		return RuntimeInstallation{}, err
	}
	if err := checkedPath(sourceDir); err != nil {
		return RuntimeInstallation{}, err
	}
	architecture, ok := runtimeArchitecture()
	if !ok {
		return RuntimeInstallation{}, ErrUnsupported
	}
	return installRuntime(root, sourceDir, architecture)
}
