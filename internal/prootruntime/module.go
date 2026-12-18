package prootruntime

import "fls-go/internal/manager"

type ModuleManifest struct {
	FormatVersion int                     `json:"format_version"`
	ID            string                  `json:"id"`
	Architecture  string                  `json:"architecture"`
	Version       string                  `json:"version"`
	Commit        string                  `json:"commit"`
	BuildTime     string                  `json:"build_time"`
	NativePackage string                  `json:"native_package"`
	LinuxPackage  string                  `json:"linux_package"`
	RuntimeSHA256 string                  `json:"runtime_manifest_sha256"`
	Files         map[string]manager.File `json:"files"`
}

type ModuleOptions struct {
	NativePackageDir, PackageDir, Archive, ArchiveSHA256, Destination string
	ModuleDir, Root, ExpectedSHA256, Listen                           string
}

type ModuleResult struct {
	State      string            `json:"state"`
	Stage      string            `json:"stage,omitempty"`
	SHA256     string            `json:"sha256,omitempty"`
	Version    string            `json:"version,omitempty"`
	Deployment *DeploymentResult `json:"deployment,omitempty"`
	Supervisor *Result           `json:"supervisor,omitempty"`
	Error      string            `json:"error,omitempty"`
}
