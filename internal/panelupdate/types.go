package panelupdate

import "time"

type Release struct {
	Tag         string `json:"tag_name"`
	Body        string `json:"body"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"published_at"`
	HTMLURL     string `json:"html_url"`
}

type Source struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Base string `json:"base"`
}

type Info struct {
	Current     string `json:"current"`
	Latest      string `json:"latest"`
	Available   bool   `json:"available"`
	CurrentTag  string `json:"current_tag"`
	Installable bool   `json:"installable"`
	Reason      string `json:"reason,omitempty"`
	Warning     string `json:"warning,omitempty"`
}

type State struct {
	ID         string    `json:"id"`
	Phase      string    `json:"phase"` // idle, downloading, verifying, restarting, succeeded, failed, rolled_back
	Version    string    `json:"version"`
	Variant    string    `json:"variant"`
	Source     string    `json:"source"`
	Bytes      int64     `json:"bytes"`
	Total      int64     `json:"total"`
	Error      string    `json:"error,omitempty"`
	Warning    string    `json:"warning,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	ChangedAt  time.Time `json:"changed_at"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
}

type SourceTestResult struct {
	Source  string `json:"source"`
	OK      bool   `json:"ok"`
	Latency int64  `json:"latency_ms"`
	Error   string `json:"error,omitempty"`
	Warning string `json:"warning,omitempty"`
}
