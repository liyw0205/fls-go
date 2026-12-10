package manager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultPathsPlatforms(t *testing.T) {
	home := t.TempDir()
	prefix := filepath.Join(home, "prefix")
	for _, goos := range []string{"linux", "android", "windows"} {
		paths, err := defaultPaths(goos, home, home, prefix, "")
		if err != nil {
			t.Fatal(err)
		}
		if goos == "windows" {
			if paths.Data != filepath.Join(home, "fls-go") || paths.Bin != "" {
				t.Fatal(paths)
			}
			continue
		}
		bin := filepath.Join(home, ".local", "bin")
		if goos == "android" {
			bin = filepath.Join(prefix, "bin")
		}
		if paths.Data != filepath.Join(home, "fls-data") || paths.Bin != bin {
			t.Fatal(paths)
		}
		override := filepath.Join(home, "custom bin")
		paths, err = defaultPaths(goos, home, "", prefix, override)
		if err != nil || paths.Bin != override {
			t.Fatal(paths, err)
		}
	}
	for _, args := range [][5]string{{"android", home, "", "", ""}, {"android", home, "", "relative", ""}, {"linux", home, "", "", "relative"}, {"windows", home, "", "", ""}, {"darwin", home, "", "", ""}} {
		if _, err := defaultPaths(args[0], args[1], args[2], args[3], args[4]); err == nil {
			t.Fatal("accepted invalid platform paths", args)
		}
	}
}

func TestInstalledPathsPreserveEntryBinding(t *testing.T) {
	home := t.TempDir()
	paths := Paths{Home: home, Root: filepath.Join(home, "program"), Bin: filepath.Join(home, "new bin"), Data: filepath.Join(home, "fls-data")}
	state := Installation{Format: 1, ID: "0123456789abcdef0123456789abcdef", Root: paths.Root, Bin: filepath.Join(home, "old bin"), Data: filepath.Join(home, "old data"), Host: "linux_arm64"}
	if err := os.Mkdir(paths.Root, 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(paths.Root, "installation.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := installedPaths(paths, state.Host, false)
	if err != nil || loaded.Bin != state.Bin {
		t.Fatal(loaded, err)
	}
	if _, err := installedPaths(paths, state.Host, true); err == nil {
		t.Fatal("explicit override replaced an existing binding")
	}
	if _, err := installedPaths(paths, "android_arm64", false); err == nil {
		t.Fatal("accepted foreign installation")
	}
	if err := os.WriteFile(filepath.Join(paths.Root, "installation.json"), []byte(`{"bin_dir":"relative"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := installedPaths(paths, state.Host, false); err == nil {
		t.Fatal("accepted malformed ownership")
	}
}
