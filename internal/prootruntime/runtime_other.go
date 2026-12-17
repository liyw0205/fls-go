//go:build !linux && !android

package prootruntime

import (
	"context"

	"fls-go/internal/manager"
	"fls-go/internal/platform"
)

func privateDirectory(string) error       { return ErrUnsupported }
func verifyPrivateDirectory(string) error { return ErrUnsupported }
func Supervise(context.Context, string, string, string, platform.ProcessSpec) (Result, error) {
	return Result{}, privateDirectory("")
}
func Control(context.Context, string, string, string) (Result, error) {
	return Result{}, privateDirectory("")
}
func preparePackage(string, manager.Package) (Prepared, error) {
	return Prepared{}, ErrUnsupported
}
func installRuntime(string, string, string) (RuntimeInstallation, error) {
	return RuntimeInstallation{}, ErrUnsupported
}
func UpgradeRuntime(string, string) (RuntimeInstallation, error) {
	return RuntimeInstallation{}, ErrUnsupported
}
func RestoreRuntime(string) (RuntimeInstallation, error) {
	return RuntimeInstallation{}, ErrUnsupported
}
func DiscardPreviousRuntime(string) (RuntimeInstallation, error) {
	return RuntimeInstallation{}, ErrUnsupported
}
