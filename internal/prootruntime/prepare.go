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
