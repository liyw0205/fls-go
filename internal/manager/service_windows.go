//go:build windows

package manager

func systemdAvailable() bool { return false }

func controlNativeService(result ServiceResult) (ServiceResult, int) {
	result.Service = "windows"
	result.State = "unsupported"
	result.Error = "Windows service control is unavailable until this installation registers and verifies its own SCM service"
	return result, 4
}
