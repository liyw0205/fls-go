package prootruntime

type Deployment struct {
	SHA256        string `json:"sha256"`
	Program       string `json:"program"`
	ProgramSHA256 string `json:"program_sha256"`
	RuntimeSHA256 string `json:"runtime_sha256"`
	Listen        string `json:"listen"`
}

type DeploymentSelection struct {
	FormatVersion int         `json:"format_version"`
	Current       Deployment  `json:"current"`
	Previous      *Deployment `json:"previous,omitempty"`
}

type DeploymentResult struct {
	State     string               `json:"state"`
	Stage     string               `json:"stage,omitempty"`
	Selection *DeploymentSelection `json:"selection,omitempty"`
	Error     string               `json:"error,omitempty"`
}

type DeploymentOptions struct {
	Root, SourceDir, PackageDir, Archive, Checksums string
	Listen, ExpectedSHA256                          string
}
