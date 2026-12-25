package buildinfo

import (
	"runtime"
	"strconv"

	"fls-go/internal/schema"
	"fls-go/web"
)

var (
	Version   = "0.1.0-dev.0"
	Commit    = "uncommitted"
	BuildTime = "unknown"
	// SchemaMinVar and SchemaMaxVar mirror schema.Current() so offline package
	// validators can read compatibility statically from the binary.
	SchemaMinVar = "0"
	SchemaMaxVar = "40"
)

func init() {
	// Static binary readers inspect the initial string values in data sections, so these
	// literals must match schema/compatibility.json exactly.
	if SchemaMinVar != strconv.Itoa(schema.Current().Min) || SchemaMaxVar != strconv.Itoa(schema.Current().Max) {
		panic("buildinfo schema variables out of sync with compatibility.json")
	}
}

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
	smin, _ := strconv.Atoi(SchemaMinVar)
	smax, _ := strconv.Atoi(SchemaMaxVar)
	if smin != compatibility.Min || smax != compatibility.Max {
		smin, smax = compatibility.Min, compatibility.Max
	}
	return Info{Version: Version, Commit: Commit, BuildTime: BuildTime, Platform: runtime.GOOS + "_" + runtime.GOARCH, GoVersion: runtime.Version(), WebSHA256: webDigest, SchemaMin: smin, SchemaMax: smax}
}
