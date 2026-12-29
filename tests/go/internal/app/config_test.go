package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"fls-go/internal/platform"
)

func TestDefaultDataDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", home)
	expected := filepath.Join(home, "fls-data")
	if runtime.GOOS == "windows" {
		expected = filepath.Join(home, "fls-go")
	}
	directory, err := DefaultDataDir()
	if err != nil || directory != expected {
		t.Fatal(directory, err)
	}
}

func TestConfigPrecedence(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLS_GO_DATA_DIR", filepath.Join(root, "env"))
	t.Setenv("FLS_GO_LISTEN", "127.0.0.1:5900")
	cfg, err := ParseConfig([]string{"--data-dir", filepath.Join(root, "cli"), "--listen", "127.0.0.1:0"})
	if err != nil || cfg.DataDir != filepath.Join(root, "cli") || cfg.Listen != "127.0.0.1:0" {
		t.Fatalf("CLI precedence: %+v %v", cfg, err)
	}
	cfg, err = ParseConfig(nil)
	if err != nil || cfg.DataDir != filepath.Join(root, "env") || cfg.Listen != "127.0.0.1:5900" {
		t.Fatalf("environment precedence: %+v %v", cfg, err)
	}
}

func TestManagedConfigBindsDataRoot(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "current")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(directory, "fls-go")
	if err := os.WriteFile(executable, []byte("synthetic"), 0700); err != nil {
		t.Fatal(err)
	}
	binding := platform.RuntimeBinding{ID: "0123456789abcdef0123456789abcdef", Root: root, DataDir: filepath.Join(t.TempDir(), "bound")}
	data, _ := json.Marshal(binding)
	if err := os.WriteFile(filepath.Join(directory, platform.BindingName), data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLS_GO_DATA_DIR", filepath.Join(t.TempDir(), "ignored"))
	cfg, err := parseConfig(nil, executable)
	if err != nil || cfg.DataDir != binding.DataDir || cfg.InstallationRoot != root {
		t.Fatal(cfg, err)
	}
	if _, err := parseConfig([]string{"--data-dir", filepath.Join(t.TempDir(), "other")}, executable); err == nil {
		t.Fatal("managed service escaped its shared instance lock")
	}
	if err := os.WriteFile(filepath.Join(root, "journal.json"), []byte("pending transaction"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := platform.CheckInstallationReady(root); err != platform.ErrBusy {
		t.Fatal(err)
	}
}

func TestConfigRejectsInvalid(t *testing.T) {
	for _, args := range [][]string{{"--listen", "garbage"}, {"--listen", "127.0.0.1:65536"}, {"--listen", "127.0.0.1:http"}, {"--data-dir", "/"}, {"extra"}, {"--unknown"}} {
		if _, err := ParseConfig(args); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

func TestServeAccessModes(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FLS_GO_DATA_DIR", root)
	t.Setenv("FLS_GO_LISTEN", "")
	check := func(want string, args ...string) {
		t.Helper()
		cfg, err := ParseConfig(args)
		if want == "" {
			if err == nil {
				t.Fatalf("accepted incompatible options %q", args)
			}
			return
		}
		if err != nil || cfg.Listen != want {
			t.Fatalf("%q: listen=%q, want %q; error=%v", args, cfg.Listen, want, err)
		}
	}
	check("0.0.0.0:5700")
	check("127.0.0.1:5700", "--local")
	check("127.0.0.1:5700", "--manual-setup")
	check("", "--local", "--listen", "127.0.0.1:9000")
	check("", "--manual-setup", "--listen", "0.0.0.0:9000")
	check("[::1]:9000", "--manual-setup", "--listen", "[::1]:9000")
	if err := os.Mkdir(filepath.Join(root, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "data", "panel.sqlite"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	check("127.0.0.1:5700") // An unconfigured data directory from older releases.
	if err := os.WriteFile(filepath.Join(root, "listen-address"), []byte("0.0.0.0:6790\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check("0.0.0.0:6790")
	check("127.0.0.1:6790", "--local")
	t.Setenv("FLS_GO_LISTEN", "0.0.0.0:6791")
	check("0.0.0.0:6791")
	check("127.0.0.1:6791", "--local")
	check("127.0.0.2:6792", "--listen", "127.0.0.2:6792")
}
