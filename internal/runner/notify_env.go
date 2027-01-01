package runner

import (
	"os"
	"path/filepath"
	"strings"
)

// notifyCompat holds the loopback endpoint and generated compatibility
// directory injected into every Run. SetNotifyCompat must be called before
// Start; Runs read it afterwards without further locking.
type notifyCompat struct {
	url string
	dir string
}

// SetNotifyCompat wires script-initiated notifications (Qinglong notify.py /
// sendNotify.js). An empty url disables the injection entirely.
func (s *Service) SetNotifyCompat(url, dir string) {
	s.notifyCompat = notifyCompat{url: url, dir: dir}
}

func environmentValue(environment []string, name string) string {
	prefix := name + "="
	for _, entry := range environment {
		if strings.HasPrefix(entry, prefix) {
			return entry[len(prefix):]
		}
	}
	return ""
}

// pathListPrepend puts dir in front of a PATH-like variable, dropping older
// copies so a retry never stacks the same directory twice.
func pathListPrepend(current, dir string) string {
	separator := string(os.PathListSeparator)
	kept := make([]string, 0, 1)
	if dir != "" {
		kept = append(kept, dir)
	}
	for _, item := range strings.Split(current, separator) {
		if item != "" && item != dir {
			kept = append(kept, item)
		}
	}
	return strings.Join(kept, separator)
}

// nodeOptionsWithRequire returns NODE_OPTIONS carrying the bootstrap require
// exactly once. Paths with spaces need the double quotes Node itself accepts.
func nodeOptionsWithRequire(current, bootstrap string) string {
	if bootstrap == "" {
		return current
	}
	marker := `--require="` + bootstrap + `"`
	for _, item := range strings.Fields(current) {
		if item == marker || item == "--require="+bootstrap {
			return current
		}
	}
	if strings.TrimSpace(current) == "" {
		return marker
	}
	return marker + " " + strings.TrimSpace(current)
}

func shellSafePath(path string) bool {
	return path != "" && !strings.ContainsAny(path, "\"\r\n\x00")
}

// withRunNotification adds the per-Run notification capability and the
// compatibility import paths to an already layered task environment. The token
// is signed for this exact Run, so retries call this again with the new id.
func (s *Service) withRunNotification(environment []string, principal, runID string) ([]string, error) {
	if s.notifications == nil || s.notifyCompat.url == "" {
		return environment, nil
	}
	token, err := s.notifications.RunToken(principal, runID)
	if err != nil {
		return nil, err
	}
	overrides := map[string]string{
		"FLS_NOTIFY_URL":   s.notifyCompat.url,
		"FLS_NOTIFY_TOKEN": token,
	}
	if dir := s.notifyCompat.dir; shellSafePath(dir) {
		// The compatibility files are importable by name (notify.py) and
		// requireable with or without ./ even when the repository has none.
		overrides["PYTHONPATH"] = pathListPrepend(environmentValue(environment, "PYTHONPATH"), dir)
		overrides["NODE_PATH"] = pathListPrepend(environmentValue(environment, "NODE_PATH"), dir)
		bootstrap := filepath.Join(dir, "notify-bootstrap.cjs")
		overrides["NODE_OPTIONS"] = nodeOptionsWithRequire(environmentValue(environment, "NODE_OPTIONS"), bootstrap)
	}
	return overlayEnvironment(environment, overrides), nil
}

// chrootForwarded hands the panel-provided part of the Run environment to the
// chroot wrapper. Entries that merely repeat the panel process's own host
// environment (Termux paths, Android loader configuration) are host noise the
// wrapper must not copy into the guest; task, global, proxy and reserved
// values that differ from the host are forwarded.
func chrootForwarded(environment []string) []string {
	if len(environment) == 0 {
		return nil
	}
	host := map[string]string{}
	for _, entry := range os.Environ() {
		if key, value, found := strings.Cut(entry, "="); found {
			host[key] = value
		}
	}
	forwarded := make([]string, 0, len(environment))
	for _, entry := range environment {
		key, value, found := strings.Cut(entry, "=")
		if !found || key == "" {
			continue
		}
		if hostValue, ok := host[key]; ok && hostValue == value {
			continue
		}
		forwarded = append(forwarded, entry)
	}
	return forwarded
}
