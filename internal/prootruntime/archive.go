package prootruntime

type RuntimeArchiveResult struct {
	State        string `json:"state"`
	Architecture string `json:"architecture,omitempty"`
	Archive      string `json:"archive,omitempty"`
	RuntimeDir   string `json:"runtime_dir,omitempty"`
	SHA256       string `json:"sha256,omitempty"`
	Error        string `json:"error,omitempty"`
}
