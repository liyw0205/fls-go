//go:build !linux && !android

package prootruntime

import (
	"context"
	"os"

	"fls-go/internal/manager"
	"fls-go/internal/platform"
)

func privateDirectory(string) error       { return ErrUnsupported }
func verifyPrivateDirectory(string) error { return ErrUnsupported }
func Supervise(context.Context, string, string, string, platform.ProcessSpec) (Result, error) {
	return Result{}, privateDirectory("")
}
func SuperviseConfig(context.Context, Config, *os.File) (Result, error) {
	return Result{}, ErrUnsupported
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
func RestoreRuntime(string, string) (RuntimeInstallation, error) {
	return RuntimeInstallation{}, ErrUnsupported
}
func DiscardPreviousRuntime(string, string) (RuntimeInstallation, error) {
	return RuntimeInstallation{}, ErrUnsupported
}
func RuntimeStatus(string) (RuntimeInstallation, error) {
	return RuntimeInstallation{}, ErrUnsupported
}
func RecoverRuntime(string) (RuntimeInstallation, error) {
	return RuntimeInstallation{}, ErrUnsupported
}
func SelectDeployment(string, string, string, string, string) (DeploymentResult, error) {
	return DeploymentResult{}, ErrUnsupported
}
func DeploymentStatus(string) (DeploymentResult, error) {
	return DeploymentResult{}, ErrUnsupported
}
func RestoreDeployment(string, string) (DeploymentResult, error) {
	return DeploymentResult{}, ErrUnsupported
}
func SuperviseDeployment(context.Context, string, *os.File) (Result, error) {
	return Result{}, ErrUnsupported
}
func StopCurrent(context.Context, string) (Result, error) {
	return Result{}, ErrUnsupported
}
func InstallDeployment(context.Context, DeploymentOptions) (DeploymentResult, error) {
	return DeploymentResult{}, ErrUnsupported
}
func PackRuntime(context.Context, string, string, string) (RuntimeArchiveResult, error) {
	return RuntimeArchiveResult{}, ErrUnsupported
}
func PackModule(context.Context, ModuleOptions) (ModuleResult, error) {
	return ModuleResult{}, ErrUnsupported
}
func InspectModule(context.Context, string) (ModuleResult, error) {
	return ModuleResult{}, ErrUnsupported
}
func InstallModule(context.Context, ModuleOptions) (ModuleResult, error) {
	return ModuleResult{}, ErrUnsupported
}
func ModuleRoot(context.Context, string) (string, error) { return "", ErrUnsupported }
func ModuleStop(context.Context, string) (Result, error) { return Result{}, ErrUnsupported }
func ModuleStatus(context.Context, string) (ModuleResult, error) {
	return ModuleResult{}, ErrUnsupported
}
func UnpackRuntime(context.Context, string, string, string, string) (RuntimeArchiveResult, error) {
	return RuntimeArchiveResult{}, ErrUnsupported
}
