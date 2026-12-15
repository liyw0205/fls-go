//go:build !linux && !windows

package manager

func systemdAvailable() bool { return false }

func controlNativeService(result ServiceResult) (ServiceResult, int) {
	result.State = "unsupported"
	result.Error = "native service management is supported on Linux systemd installations only"
	return result, 4
}
