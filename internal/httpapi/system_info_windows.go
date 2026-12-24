//go:build windows

package httpapi

func fillMemAndDisk(info *systemInfoPayload, dir string) {
	_ = info
	_ = dir
}
