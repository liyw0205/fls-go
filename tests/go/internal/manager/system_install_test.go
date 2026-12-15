//go:build linux

package manager

import (
	"os"
	"path/filepath"
	"testing"

	"fls-go/internal/platform"
)

func TestSystemInstallKeepsRuntimeWritableOnlyByTheServiceIdentity(t *testing.T) {
	f := buildFixtures(t)
	home := t.TempDir()
	m := &Manager{
		Host: f.host,
		Paths: Paths{
			Home: home, Root: filepath.Join(home, "opt", "fls-go"),
			Data: filepath.Join(home, "var", "lib", "fls-go"), Bin: filepath.Join(home, "usr", "local", "bin"), System: true,
		},
		systemIdentity: func() (uint32, uint32, string, error) {
			return uint32(os.Getuid()), uint32(os.Getgid()), "testuser", nil
		},
		systemOwner: func(path string, uid, gid uint32) error { return os.Chown(path, int(uid), int(gid)) },
	}
	options := Options{Action: "install", PackageDir: f.firstDir, System: true, NoStart: true}
	var result Result
	if err := m.execute(options, &result); err != nil {
		t.Fatal(err)
	}
	state, err := readInstallation(m.Paths.Root, f.host, m.Paths.Bin)
	if err != nil || state == nil || !state.System || state.ServiceUID != uint32(os.Getuid()) || state.ServiceGID != uint32(os.Getgid()) || state.ServiceUser != "testuser" {
		t.Fatal(state, err)
	}
	for path, want := range map[string]os.FileMode{
		m.Paths.Root:                           0755,
		filepath.Join(m.Paths.Root, "current"): 0755,
		filepath.Join(m.Paths.Root, "current", platform.BindingName): 0644,
		filepath.Join(m.Paths.Root, "installation.json"):             0644,
		m.Paths.Data: 0700,
		filepath.Join(m.Paths.Data, "instance.lock"): 0600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(path, err)
		}
		if info.Mode().Perm() != want {
			t.Fatalf("%s mode=%o want=%o", path, info.Mode().Perm(), want)
		}
	}
	if _, err := platform.LoadRuntimeBinding(filepath.Join(m.Paths.Root, "current", "fls-go")); err != nil {
		t.Fatal("unprivileged service cannot read its runtime binding", err)
	}
	entries, err := os.ReadDir(m.Paths.Bin)
	if err != nil || len(entries) != 2 {
		t.Fatal(entries, err)
	}
}
