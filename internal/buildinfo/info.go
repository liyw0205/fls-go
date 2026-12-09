package buildinfo

import (
	"runtime"

	"fls-go/internal/schema"
	"fls-go/web"
)

var (
	Version   = "0.1.0-dev.0"
	Commit    = "uncommitted"
	BuildTime = "unknown"
)

type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
	Platform  string `json:"platform"`
	GoVersion string `json:"go_version"`
	WebSHA256 string `json:"web_sha256"`
	SchemaMin int    `json:"schema_min"`
	SchemaMax int    `json:"schema_max"`
}

var webDigest = web.Digest()

func Current() Info {
	compatibility := schema.Current()
	return Info{Version: Version, Commit: Commit, BuildTime: BuildTime, Platform: runtime.GOOS + "_" + runtime.GOARCH, GoVersion: runtime.Version(), WebSHA256: webDigest, SchemaMin: compatibility.Min, SchemaMax: compatibility.Max}
}
