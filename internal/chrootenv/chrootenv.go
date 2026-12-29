// Package chrootenv manages the locked Linux rootfs that the native Android
// module ships inside its ZIP. The panel stays a native process; this package
// provisions "$FLS_GO_CHROOT" from the verified rootfs.tar.gz, keeps its
// mounts alive, and routes script runtimes (Python, Bash, Node, ...) through
// chroot so tasks execute inside a real Linux userland without Termux.
package chrootenv

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// EnvRootfs points at the directory that will hold the unpacked rootfs.
	// The native module's service.sh exports it as /data/adb/fls-go-native/rootfs.
	EnvRootfs = "FLS_GO_CHROOT"
	// EnvModuleDir is the flashed module directory that ships rootfs.tar.gz.
	EnvModuleDir = "FLS_GO_MODULE_DIR"

	StateFileName    = "fls-chroot-state.json"
	RuntimesFileName = "fls-chroot-runtimes.json"
	ModuleManifest   = "rootfs.json"
	ModuleArchive    = "rootfs.tar.gz"

	StateAbsent = "absent"
	StateReady  = "ready"
	StateStale  = "stale"
	StateBroken = "broken"

	// PrepareKind is the job kind used for install/rebuild provisioning.
	PrepareKind = "chrootenv.prepare"
)

var (
	ErrNotConfigured = errors.New("chroot runtime environment is not configured on this host")
	ErrModuleMissing = errors.New("the flashed module does not ship the locked rootfs")
	ErrBusy          = errors.New("a runtime environment job is already running")

	sha256Pattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	namePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// StandardPath is the Linux PATH used for every chroot command.
const StandardPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// ModuleInfo is the verification record shipped inside the module ZIP.
type ModuleInfo struct {
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size"`
	Release      string `json:"release"`
	Architecture string `json:"architecture"`
}

// State is the provisioning marker written at the root of the rootfs.
type State struct {
	FormatVersion int    `json:"format_version"`
	State         string `json:"state"`
	SHA256        string `json:"sha256,omitempty"`
	Release       string `json:"release,omitempty"`
	Size          int64  `json:"size,omitempty"`
	PreparedAt    string `json:"prepared_at,omitempty"`
	Error         string `json:"error,omitempty"`
}

// Status is what the panel exposes to the Dependencies page.
type Status struct {
	Configured      bool   `json:"configured"`
	Ready           bool   `json:"ready"`
	State           string `json:"state"`
	Release         string `json:"release,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	PreparedAt      string `json:"prepared_at,omitempty"`
	ModuleAvailable bool   `json:"module_available"`
	ModuleSHA256    string `json:"module_sha256,omitempty"`
	ModuleRelease   string `json:"module_release,omitempty"`
	NeedsRebuild    bool   `json:"needs_rebuild"`
	Error           string `json:"error,omitempty"`
}

func cleanDir(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !strings.HasPrefix(value, "/") || filepathCleansTo(value) || strings.ContainsAny(value, ":\x00\r\n ") {
		return ""
	}
	return value
}

// filepathCleansTo reports whether the path is not already clean or escapes
// the root through traversal segments.
func filepathCleansTo(path string) bool {
	if filepath.Clean(path) != path {
		return true
	}
	for _, segment := range strings.Split(strings.Trim(path, "/"), "/") {
		if segment == ".." || segment == "." || segment == "" {
			return true
		}
	}
	return false
}

func validSHA(value string) bool { return sha256Pattern.MatchString(value) }

// runtimePackages maps a panel runtime name to Debian packages installed in
// the chroot. typescript is handled through npm inside the chroot.
var runtimePackages = map[string]string{
	"python": "python3 python3-pip python3-venv",
	"bash":   "bash",
	"node":   "nodejs npm",
	"php":    "php-cli",
	"ruby":   "ruby",
	"perl":   "perl",
	"lua":    "lua5.4",
	"java":   "openjdk-17-jre-headless",
}

func packagesForRuntime(name string) (string, bool) {
	packages, ok := runtimePackages[name]
	return packages, ok
}
