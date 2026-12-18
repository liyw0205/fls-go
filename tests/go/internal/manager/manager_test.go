package manager

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"fls-go/internal/app"
	"fls-go/internal/platform"
	"fls-go/internal/releasearchive"
	"fls-go/internal/schema"
)

func TestControlSystemdConfirmsServiceLifecycleAndRejectsMissingUnit(t *testing.T) {
	var calls []string
	active := false
	runner := func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, args[0])
		if args[0] == "show" {
			state, unitState := "inactive", "disabled"
			if active {
				state, unitState = "active", "enabled"
			}
			return []byte("LoadState=loaded\nActiveState=" + state + "\nUnitFileState=" + unitState + "\nExecStart={ path=/opt/fls-go/current/fls-go ; argv[]=/opt/fls-go/current/fls-go serve --data-dir /var/lib/fls-go ; ignore_errors=no }\n"), nil
		}
		if args[0] == "start" {
			active = true
			return nil, nil
		}
		t.Fatalf("unexpected systemctl command: %v", args)
		return nil, nil
	}
	result, code := controlSystemd(ServiceResult{Action: "start"}, runner, "/opt/fls-go/current/fls-go", "/var/lib/fls-go")
	if code != 0 || !result.Installed || !result.Enabled || result.State != "active" {
		t.Fatal(result, code)
	}
	if !reflect.DeepEqual(calls, []string{"show", "start", "show"}) {
		t.Fatal(calls)
	}
	called := false
	missing := func(_ context.Context, args ...string) ([]byte, error) {
		called = true
		return []byte("LoadState=not-found\nActiveState=inactive\nUnitFileState=disabled\n"), nil
	}
	result, code = controlSystemd(ServiceResult{Action: "restart"}, missing, "/opt/fls-go/current/fls-go", "/var/lib/fls-go")
	if code != 4 || result.State != "not_installed" || result.Error == "" || !called {
		t.Fatal(result, code, called)
	}
}

func TestMatchesSystemdCommandRequiresExactExecutableArguments(t *testing.T) {
	executable := "/opt/fls-go/current/fls-go"
	dataDir := "/var/lib/fls-go"
	valid := "{ path=" + executable + " ; argv[]=" + executable + " serve --data-dir " + dataDir + " ; ignore_errors=no }"
	if !matchesSystemdCommand(valid, executable, dataDir) {
		t.Fatal("expected the exact managed service command to match")
	}
	for _, command := range []string{
		strings.Replace(valid, "serve --data-dir", "serve --listen 0.0.0.0:5700 --data-dir", 1),
		strings.Replace(valid, " --data-dir "+dataDir, " --data-dir "+dataDir+" --extra", 1),
		strings.Replace(valid, "path="+executable, "path=/usr/bin/other", 1),
		strings.Replace(valid, "path=", "path="+executable+"-other ; duplicate=1 ; path=", 1),
	} {
		if matchesSystemdCommand(command, executable, dataDir) {
			t.Fatalf("accepted a non-identical or malformed service command: %q", command)
		}
	}
	escaped := "{ path=/opt/fls\\x20go/current/fls-go ; argv[]=/opt/fls\\x20go/current/fls-go serve --data-dir /var/lib/fls\\x20go ; ignore_errors=no }"
	if !matchesSystemdCommand(escaped, "/opt/fls go/current/fls-go", "/var/lib/fls go") {
		t.Fatal("did not match a systemd-escaped installation path")
	}
	separators := `{ path=/opt/fls\x3bgo/\x7bbin\x7d/fls-go ; argv[]=/opt/fls\x3bgo/\x7bbin\x7d/fls-go serve --data-dir /var/lib/fls\x3bgo ; ignore_errors=no }`
	if !matchesSystemdCommand(separators, "/opt/fls;go/{bin}/fls-go", "/var/lib/fls;go") {
		t.Fatal("did not match systemd-escaped command separators")
	}
}

func TestVersionOrder(t *testing.T) {
	for _, pair := range [][2]string{{"1.0.0", "1.0.0-rc.9"}, {"1.0.0-rc.1", "1.0.0-dev.99"}, {"1.0.0-dev.11", "1.0.0-dev.2"}, {"1.0.1-dev.1", "1.0.0"}, {"100000000000000000000.0.0", "9.0.0"}} {
		if !newerVersion(pair[0], pair[1]) || newerVersion(pair[1], pair[0]) {
			t.Fatal(pair)
		}
	}
	for _, pair := range [][2]string{{"1.0.0", "1.0.0"}, {"1.0.0-dev.0", "1.0.0-dev.1"}, {"01.0.0", "0.1.0"}} {
		if newerVersion(pair[0], pair[1]) {
			t.Fatal(pair)
		}
	}
}

func TestDirectionalPathOwnership(t *testing.T) {
	root := t.TempDir()
	current := filepath.Join(root, "programs", "current")
	if !containsPath(current, filepath.Join(current, "fls-goctl")) || containsPath(current, filepath.Join(root, "fls-goctl")) || containsPath(current, filepath.Join(root, "programs", "current-other", "fls-goctl")) {
		t.Fatal("external manager was confused with installed executable")
	}
	if !overlaps(root, current) || !overlaps(current, root) || overlaps(current, filepath.Join(root, "data")) {
		t.Fatal("data/program overlap check changed")
	}
}
func TestParseManagementOptions(t *testing.T) {
	for _, args := range [][]string{{"--package-dir", "x"}, {"--archive", "a", "--checksums", "s", "--user", "--yes", "--json"}} {
		options, err := Parse("install", args)
		if err != nil || !options.NoStart {
			t.Fatal(options, err)
		}
	}
	options, err := Parse("install", []string{"--package-dir", "x", "--system"})
	if (runtime.GOOS == "linux" || runtime.GOOS == "windows") && (err != nil || !options.System) || (runtime.GOOS != "linux" && runtime.GOOS != "windows") && (err == nil || failure(err).Code != 4) {
		t.Fatal(options, err)
	}
	for _, item := range []struct {
		action string
		args   []string
		code   int
	}{
		{"install", nil, 2}, {"install", []string{"--package-dir", "x", "--archive", "a"}, 2},
		{"install", []string{"--user", "--system", "--package-dir", "x"}, 2},
		{"install", []string{"--repo", "fixture/fls-go"}, 0}, {"install", []string{"--repo", "bad/../path"}, 2},
		{"install", []string{"--repo", "fixture/fls-go", "--version", "v1.2.3-dev.1"}, 2},
		{"install", []string{"--repo", "fixture/fls-go", "--version", "v1.2.3-dev.1", "--channel", "prerelease"}, 0},
		{"update", []string{"--repo", "fixture/fls-go", "--channel", "prerelease", "--yes"}, 0},
		{"install", []string{"--package-dir", "x", "--no-start=false"}, 4},
		{"install", []string{"--module", "magisk"}, 4},
		{"uninstall", []string{"--purge-data", "--yes"}, 4}, {"update", []string{"--package-dir", "x"}, 2},
		{"uninstall", nil, 2}, {"uninstall", []string{"--yes", "--package-dir", "x"}, 2}, {"install", []string{"--unknown"}, 2},
	} {
		_, err := Parse(item.action, item.args)
		if item.code == 0 && err == nil {
			continue
		}
		if err == nil || failure(err).Code != item.code {
			t.Fatal(item, err)
		}
	}
}

func TestSystemPathsUseFixedPlatformLocations(t *testing.T) {
	paths, err := SystemPaths()
	if runtime.GOOS == "windows" {
		if err != nil || !paths.System || filepath.Base(paths.Root) != "fls-go" || filepath.Base(paths.Data) != "fls-go" || paths.Bin != "" || !filepath.IsAbs(paths.Root) || !filepath.IsAbs(paths.Data) {
			t.Fatal(paths, err)
		}
		return
	}
	if runtime.GOOS != "linux" {
		if err == nil {
			t.Fatal("system paths were exposed on an unsupported platform", paths)
		}
		return
	}
	if err != nil || !paths.System || paths.Root != "/opt/fls-go" || paths.Data != "/var/lib/fls-go" || paths.Bin != "/usr/local/bin" {
		t.Fatal(paths, err)
	}
}

type fixtures struct {
	first, second                            Package
	firstDir, secondDir, archive, sums, host string
}

type serviceLog struct{ ready chan string }

func (log serviceLog) Write(data []byte) (int, error) {
	var value struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return 0, err
	}
	if value.Address != "" {
		select {
		case log.ready <- value.Address:
		default:
		}
	}
	return len(data), nil
}

func commandForTest(t *testing.T, dir string, env []string, program string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", program, args, err, output)
	}
	return strings.TrimSpace(string(output))
}
func writeTestFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}
func buildFixtures(t *testing.T) fixtures {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	output := filepath.Join(root, "packages")
	goTool := os.Getenv("GO")
	if goTool == "" {
		goTool = "go"
	}
	host := "linux_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		host = "windows_" + runtime.GOARCH
	} else if runtime.GOOS == "android" {
		host = "android_" + runtime.GOARCH
	}
	packageID := host
	if host == "android_arm64" {
		packageID = "termux_arm64"
	}
	parts := strings.Split(host, "_")
	env := []string{"GOOS=" + parts[0], "GOARCH=" + parts[1], "CGO_ENABLED=0", "GOWORK=off"}
	files := map[string]string{
		"go.mod":                     "module fls-go\n\ngo 1.26.0\n",
		".gitignore":                 "/web/dist/\n",
		"web/assets.go":              "package web\nimport (\"embed\";\"crypto/sha256\";\"fmt\";\"io/fs\";\"strings\")\n//go:embed dist\nvar embedded embed.FS\nfunc Digest() string {h:=sha256.New();fs.WalkDir(embedded,\"dist\",func(p string,e fs.DirEntry,err error)error {if err!=nil{return err};if e.IsDir(){return nil};b,_:=embedded.ReadFile(p);h.Write([]byte(strings.TrimPrefix(p,\"dist/\")));h.Write([]byte{0});h.Write(b);h.Write([]byte{0});return nil});return fmt.Sprintf(\"%x\",h.Sum(nil))}\n",
		"internal/buildinfo/info.go": "package buildinfo\nimport \"fls-go/web\"\nvar Version=\"unreleased\"\nvar Commit=\"unknown\"\nvar BuildTime=\"unknown\"\nfunc Info() map[string]string {return map[string]string{\"version\":Version,\"commit\":Commit,\"build_time\":BuildTime,\"web\":web.Digest()}}\n",
		"cmd/fls-go/main.go":         "package main\nimport (\"encoding/json\";\"os\";\"fls-go/internal/buildinfo\")\nfunc main(){json.NewEncoder(os.Stdout).Encode(buildinfo.Info())}\n",
		"cmd/fls-goctl/main.go":      "package main\nimport (\"encoding/json\";\"os\";\"fls-go/internal/buildinfo\")\nfunc main(){json.NewEncoder(os.Stdout).Encode(buildinfo.Info())}\n",
	}
	for name, data := range files {
		writeTestFile(t, filepath.Join(source, name), []byte(data), 0600)
	}
	gitEnv := []string{"GIT_CONFIG_GLOBAL=" + filepath.Join(root, "no-global"), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_DATE=2026-12-09T00:00:00Z", "GIT_COMMITTER_DATE=2026-12-09T00:00:00Z"}
	commandForTest(t, source, gitEnv, "git", "init", "-b", "main")
	commandForTest(t, source, gitEnv, "git", "add", ".")
	commandForTest(t, source, gitEnv, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Synthetic fixture")
	build := func(version string) (Package, string) {
		commit := commandForTest(t, source, gitEnv, "git", "rev-parse", "HEAD")
		metadata, _ := json.Marshal(map[string]string{"version": version, "commit": commit, "node": "24.15.0", "npm": "11.17.0"})
		for name, data := range map[string][]byte{"build.json": metadata, "index.html": []byte("<html>synthetic</html>"), "assets/app.js": []byte("console.log('synthetic')"), "assets/app.css": []byte("body{color:black}")} {
			writeTestFile(t, filepath.Join(source, "web/dist", name), data, 0600)
		}
		archive := releasearchive.Archive{Root: "fls-go_" + version + "_" + packageID, Files: make(map[string]releasearchive.Entry)}
		manifest := Manifest{Format: 1, Tag: "v" + version, Version: version, Commit: commit, Channel: "dev", BuildTime: "2026-12-09T00:00:00Z", Files: make(map[string]File)}
		manifest.Platform.ID = packageID
		manifest.Platform.OS = parts[0]
		manifest.Platform.Arch = parts[1]
		manifest.Schema.Min = schema.Current().Min
		manifest.Schema.Max = schema.Current().Max
		manifest.Toolchains.Go = strings.TrimPrefix(commandForTest(t, source, nil, goTool, "env", "GOVERSION"), "go")
		manifest.Toolchains.Node = "24.15.0"
		manifest.Toolchains.NPM = "11.17.0"
		for _, name := range []string{binaryName("fls-go", host), binaryName("fls-goctl", host)} {
			path := filepath.Join(output, version, name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			commandForTest(t, source, env, goTool, "build", "-trimpath", "-ldflags", "-X fls-go/internal/buildinfo.Version="+version+" -X fls-go/internal/buildinfo.Commit="+commit+" -X fls-go/internal/buildinfo.BuildTime="+manifest.BuildTime, "-o", path, "./cmd/"+strings.TrimSuffix(name, ".exe"))
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			archive.Files[name] = releasearchive.Entry{Data: data, Mode: 0755}
		}
		for _, name := range []string{"THIRD_PARTY_NOTICES", "RUNNING.md"} {
			archive.Files[name] = releasearchive.Entry{Data: []byte("Synthetic fixture; not a release."), Mode: 0644}
		}
		for name, entry := range archive.Files {
			manifest.Files[name] = File{int64(len(entry.Data)), digest(entry.Data), uint32(entry.Mode)}
		}
		webFiles, webDigest, err := releasearchive.EmbeddedWeb(archive.Files[binaryName("fls-go", host)].Data)
		if err != nil {
			t.Fatal(err)
		}
		manifest.WebSHA256 = webDigest
		for name, data := range webFiles {
			manifest.WebFiles = append(manifest.WebFiles, struct {
				Path   string `json:"path"`
				Size   int64  `json:"size"`
				SHA256 string `json:"sha256"`
			}{name, int64(len(data)), digest(data)})
		}
		data, _ := json.Marshal(manifest)
		archive.Files["manifest.json"] = releasearchive.Entry{Data: data, Mode: 0644}
		pkg, err := validatePackage(archive, host)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, archive.Root)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, entry := range archive.Files {
			writeTestFile(t, filepath.Join(dir, name), entry.Data, entry.Mode)
		}
		return pkg, dir
	}
	f := fixtures{host: host}
	f.first, f.firstDir = build("0.1.0-dev.1")
	writeTestFile(t, filepath.Join(source, "second-version"), []byte("independent commit"), 0600)
	commandForTest(t, source, gitEnv, "git", "add", "second-version")
	commandForTest(t, source, gitEnv, "git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Second synthetic version")
	f.second, f.secondDir = build("0.1.1-dev.1")
	format := "tar.gz"
	if parts[0] == "windows" {
		format = "zip"
	}
	f.archive = filepath.Join(root, f.second.Archive.Root+"."+format)
	f.sums = filepath.Join(root, "SHA256SUMS")
	var buffer bytes.Buffer
	if err := releasearchive.Write(&buffer, f.second.Archive, format, 1796774400); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, f.archive, buffer.Bytes(), 0600)
	writeTestFile(t, f.sums, []byte(digest(buffer.Bytes())+"  "+filepath.Base(f.archive)+"\n"), 0600)
	return f
}
func testManager(t *testing.T, f fixtures) *Manager {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if runtime.GOOS == "windows" {
		bin = ""
	}
	return &Manager{Host: f.host, Paths: Paths{Home: home, Root: filepath.Join(home, "programs/fls-go"), Data: filepath.Join(home, "runtime"), Bin: bin}}
}
func apply(t *testing.T, m *Manager, options Options, want int) Result {
	t.Helper()
	result, code := m.Run(options)
	if code != want {
		t.Fatalf("%s code=%d want=%d: %+v", options.Action, code, want, result)
	}
	if code != 0 && result.State == "success" {
		t.Fatal("failure claimed success")
	}
	return result
}
func TestOfflineLifecycle(t *testing.T) {
	f := buildFixtures(t)
	if pkg, err := ReadPackage(f.firstDir, "", "", f.host); err != nil || pkg.Manifest.Version != f.first.Manifest.Version {
		t.Fatalf("verified package reader changed release identity: %+v %v", pkg.Manifest, err)
	}
	install := Options{Action: "install", PackageDir: f.firstDir, NoStart: true}
	update := Options{Action: "update", Archive: f.archive, Checksums: f.sums, NoStart: true, Yes: true}
	uninstall := Options{Action: "uninstall", NoStart: true, Yes: true}
	t.Run("database-schema-gate-preserves-program-and-data", func(t *testing.T) {
		for _, dry := range []bool{true, false} {
			m := testManager(t, f)
			first := apply(t, m, install, 0)
			before, err := os.ReadFile(filepath.Join(first.ProgramDir, binaryName("fls-go", f.host)))
			if err != nil {
				t.Fatal(err)
			}
			header := make([]byte, 100)
			copy(header, "SQLite format 3\x00")
			binary.BigEndian.PutUint32(header[60:64], uint32(schema.Current().Max+1))
			path := filepath.Join(first.DataDir, "data/panel.sqlite")
			writeTestFile(t, path, header, 0600)
			options := update
			options.DryRun = dry
			apply(t, m, options, 3)
			after, err := os.ReadFile(filepath.Join(first.ProgramDir, binaryName("fls-go", f.host)))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("schema rejection switched the program", err)
			}
			data, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(data, header) {
				t.Fatal("schema rejection changed the database", err)
			}
			if _, err := os.Stat(filepath.Join(m.Paths.Root, "journal.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("schema rejection created a transaction", err)
			}
		}
	})
	t.Run("install-update-uninstall-retain-and-reinstall", func(t *testing.T) {
		m := testManager(t, f)
		first := apply(t, m, install, 0)
		if first.Version != f.first.Manifest.Version || first.ProgramDir != filepath.Join(m.Paths.Root, "current") {
			t.Fatal(first)
		}
		sentinel := filepath.Join(first.DataDir, "scripts/sentinel")
		writeTestFile(t, sentinel, []byte("synthetic user data"), 0600)
		active, err := platform.AcquireLock(filepath.Join(first.DataDir, "instance.lock"))
		if err != nil {
			t.Fatal(err)
		}
		apply(t, m, update, 6)
		apply(t, m, uninstall, 6)
		active.Close()
		next := apply(t, m, update, 0)
		if next.PreviousVersion != first.Version || next.Version != f.second.Manifest.Version {
			t.Fatal(next)
		}
		for _, name := range []string{binaryName("fls-go", f.host), binaryName("fls-goctl", f.host)} {
			data, err := os.ReadFile(filepath.Join(next.ProgramDir, name))
			if err != nil || digest(data) != f.second.Manifest.Files[name].SHA256 {
				t.Fatal("actual binary was not switched", err)
			}
		}
		apply(t, m, update, 3)
		apply(t, m, Options{Action: "update", PackageDir: f.firstDir, NoStart: true, Yes: true}, 3)
		removed := apply(t, m, uninstall, 0)
		if !removed.RetainedData {
			t.Fatal(removed)
		}
		if _, err := os.Stat(removed.ProgramDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("current program retained", err)
		}
		if data, err := os.ReadFile(sentinel); err != nil || string(data) != "synthetic user data" {
			t.Fatal("data changed", err)
		}
		apply(t, m, install, 0)
	})
	t.Run("dry-run-has-no-write-side-effects", func(t *testing.T) {
		m := testManager(t, f)
		options := install
		options.DryRun = true
		apply(t, m, options, 0)
		entries, err := os.ReadDir(m.Paths.Home)
		if err != nil || len(entries) != 0 {
			t.Fatal(entries, err)
		}
		apply(t, m, install, 0)
		options = update
		options.DryRun = true
		apply(t, m, options, 0)
		state, err := readInstallation(m.Paths.Root, m.Host, m.Paths.Bin)
		if err != nil || state.Current.Version != f.first.Manifest.Version {
			t.Fatal(state, err)
		}
	})
	t.Run("real-native-service-excludes-update-and-uninstall", func(t *testing.T) {
		m := testManager(t, f)
		apply(t, m, install, 0)
		ready := make(chan string, 1)
		done := make(chan error, 1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			done <- app.Run(ctx, app.Config{Listen: "127.0.0.1:0", DataDir: m.Paths.Data, InstallationRoot: m.Paths.Root}, slog.New(slog.NewJSONHandler(serviceLog{ready}, nil)))
		}()
		select {
		case <-ready:
		case err := <-done:
			t.Fatal(err)
		case <-time.After(5 * time.Second):
			t.Fatal("native service did not start")
		}
		apply(t, m, update, 6)
		apply(t, m, uninstall, 6)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("native service did not exit")
		}
		apply(t, m, update, 0)
	})
	t.Run("manifest-binary-and-web-tampering-refused", func(t *testing.T) {
		candidate := releasearchive.Archive{Root: f.first.Archive.Root, Files: make(map[string]releasearchive.Entry)}
		for name, entry := range f.first.Archive.Files {
			candidate.Files[name] = entry
		}
		var candidateManifest Manifest
		if err := json.Unmarshal(candidate.Files["manifest.json"].Data, &candidateManifest); err != nil {
			t.Fatal(err)
		}
		candidateManifest.Tag = ""
		candidateData, err := json.Marshal(candidateManifest)
		if err != nil {
			t.Fatal(err)
		}
		candidate.Files["manifest.json"] = releasearchive.Entry{Data: candidateData, Mode: 0644}
		if _, err := validatePackage(candidate, f.host); err != nil {
			t.Fatalf("untagged dev candidate was rejected: %v", err)
		}
		for _, mutate := range []func(*Manifest){func(m *Manifest) { m.Format = 2 }, func(m *Manifest) { m.Version = "9.9.9-dev.1"; m.Tag = "v" + m.Version }, func(m *Manifest) { m.Commit = strings.Repeat("0", 40) }, func(m *Manifest) { m.Schema.Max = schema.Current().Max + 1 }, func(m *Manifest) { m.WebSHA256 = strings.Repeat("0", 64) }, func(m *Manifest) { m.WebFiles[0].SHA256 = strings.Repeat("0", 64) }, func(m *Manifest) { m.Toolchains.Go = "1.26.3" }, func(m *Manifest) { m.Platform.Arch = "invalid" }, func(m *Manifest) { delete(m.Files, "RUNNING.md") }} {
			data, _ := json.Marshal(f.first.Manifest)
			var manifest Manifest
			json.Unmarshal(data, &manifest)
			mutate(&manifest)
			archive := releasearchive.Archive{Root: f.first.Archive.Root, Files: make(map[string]releasearchive.Entry)}
			for name, entry := range f.first.Archive.Files {
				archive.Files[name] = entry
			}
			data, _ = json.Marshal(manifest)
			archive.Files["manifest.json"] = releasearchive.Entry{Data: data, Mode: 0644}
			if _, err := validatePackage(archive, f.host); err == nil {
				t.Fatal("accepted manifest mutation")
			}
		}
		archive := releasearchive.Archive{Root: f.first.Archive.Root, Files: make(map[string]releasearchive.Entry)}
		for name, entry := range f.first.Archive.Files {
			archive.Files[name] = entry
		}
		name := binaryName("fls-go", f.host)
		archive.Files[name] = f.second.Archive.Files[name]
		data, _ := json.Marshal(f.first.Manifest)
		var manifest Manifest
		json.Unmarshal(data, &manifest)
		manifest.Files[name] = f.second.Manifest.Files[name]
		data, _ = json.Marshal(manifest)
		archive.Files["manifest.json"] = releasearchive.Entry{Data: data, Mode: 0644}
		if _, err := validatePackage(archive, f.host); err == nil {
			t.Fatal("accepted binary with self-consistent hash but wrong actual identity")
		}
		for _, data := range [][]byte{nil, []byte("not an object"), f.first.Archive.Files[name].Data[:128]} {
			if _, _, err := releasearchive.EmbeddedWeb(data); err == nil {
				t.Fatal("accepted malformed binary")
			}
		}
	})
	t.Run("checksum-duplicates-and-unsafe-input-links-refused", func(t *testing.T) {
		original, err := os.ReadFile(f.sums)
		if err != nil {
			t.Fatal(err)
		}
		defer writeTestFile(t, f.sums, original, 0600)
		for _, sums := range []string{string(original) + string(original), strings.Repeat("a", 64) + "  ../escape\n", "malformed\n", strings.Repeat("a", 64) + "  other.tar.gz\n"} {
			writeTestFile(t, f.sums, []byte(sums), 0600)
			m := testManager(t, f)
			apply(t, m, Options{Action: "install", Archive: f.archive, Checksums: f.sums, NoStart: true}, 3)
		}
		if runtime.GOOS != "windows" {
			m := testManager(t, f)
			linked := filepath.Join(m.Paths.Home, "linked-package")
			if err := os.Symlink(f.firstDir, linked); err != nil {
				t.Fatal(err)
			}
			options := install
			options.PackageDir = linked
			apply(t, m, options, 3)
		}
	})
	t.Run("bad-archive-and-platform-do-not-create-roots", func(t *testing.T) {
		m := testManager(t, f)
		bad := install
		m.Host = "android_arm64"
		if m.Host == f.host {
			m.Host = "linux_arm64"
		}
		apply(t, m, bad, 4)
		m.Host = f.host
		original, err := os.ReadFile(f.sums)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, f.sums, []byte(strings.Repeat("0", 64)+"  "+filepath.Base(f.archive)+"\n"), 0600)
		bad = Options{Action: "install", Archive: f.archive, Checksums: f.sums, NoStart: true}
		apply(t, m, bad, 3)
		writeTestFile(t, f.sums, original, 0600)
		entries, err := os.ReadDir(m.Paths.Home)
		if err != nil || len(entries) != 0 {
			t.Fatal(entries, err)
		}
	})
	t.Run("unowned-data-programs-and-entry-are-preserved", func(t *testing.T) {
		for _, kind := range []string{"data", "programs", "entry"} {
			m := testManager(t, f)
			var path string
			switch kind {
			case "data":
				path = filepath.Join(m.Paths.Data, "sentinel")
			case "programs":
				path = filepath.Join(m.Paths.Root, "sentinel")
			case "entry":
				if m.Paths.Bin == "" {
					continue
				}
				path = filepath.Join(m.Paths.Bin, "fls-go")
			}
			writeTestFile(t, path, []byte("unowned"), 0600)
			apply(t, m, install, 3)
			if data, err := os.ReadFile(path); err != nil || string(data) != "unowned" {
				t.Fatal(kind, err)
			}
		}
	})
	t.Run("data-path-mismatch-root-and-overlap-refused", func(t *testing.T) {
		m := testManager(t, f)
		for _, path := range []string{m.Paths.Home, filepath.Join(m.Paths.Root, "data"), filepath.Dir(m.Paths.Root)} {
			options := install
			options.DataDir = path
			apply(t, m, options, 3)
		}
		apply(t, m, install, 0)
		options := update
		options.DataDir = filepath.Join(m.Paths.Home, "other-runtime")
		apply(t, m, options, 3)
	})
	t.Run("symlinks-and-user-program-changes-refused", func(t *testing.T) {
		m := testManager(t, f)
		apply(t, m, install, 0)
		path := filepath.Join(m.Paths.Root, "current", "unowned")
		writeTestFile(t, path, []byte("keep"), 0600)
		apply(t, m, update, 3)
		apply(t, m, uninstall, 3)
		os.Remove(path)
		path = filepath.Join(m.Paths.Root, "current", binaryName("fls-go", f.host))
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, []byte("changed"), 0755)
		apply(t, m, update, 3)
		writeTestFile(t, path, original, 0755)
		if runtime.GOOS != "windows" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(m.Paths.Home, "outside")
			writeTestFile(t, outside, original, 0755)
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
			apply(t, m, update, 3)
			if data, err := os.ReadFile(outside); err != nil || digest(data) != digest(original) {
				t.Fatal("outside changed", err)
			}
		}
	})
	t.Run("concurrent-management-rejected-by-install-lock", func(t *testing.T) {
		m := testManager(t, f)
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan int, 1)
		m.checkpoint = func(point string) error {
			if point == "prepared" {
				close(entered)
				<-release
			}
			return nil
		}
		go func() { _, code := m.Run(install); done <- code }()
		select {
		case <-entered:
		case <-time.After(30 * time.Second):
			t.Fatal("install did not prepare")
		}
		other := &Manager{Paths: m.Paths, Host: m.Host}
		apply(t, other, install, 6)
		close(release)
		select {
		case code := <-done:
			if code != 0 {
				t.Fatal(code)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("install did not finish")
		}
	})
	for _, action := range []string{"install", "update", "uninstall"} {
		for _, point := range []string{"preparing", "prepared", "before-switch", "switched", "committed"} {
			if action == "uninstall" && (point == "prepared" || point == "preparing") {
				continue
			}
			t.Run("recover-"+action+"-"+point, func(t *testing.T) {
				m := testManager(t, f)
				options := install
				if action != "install" {
					apply(t, m, install, 0)
					if action == "update" {
						options = update
					} else {
						options = uninstall
					}
				}
				m.checkpoint = func(name string) error {
					if name == point {
						return errors.New("injected interruption")
					}
					return nil
				}
				apply(t, m, options, 7)
				m.checkpoint = nil
				if err := platform.CheckInstallationReady(m.Paths.Root); !errors.Is(err, platform.ErrBusy) {
					t.Fatal("unresolved transaction permits serving", err)
				}
				// Pre-commit interruptions roll back and retry. A committed request
				// finishes its cleanup and returns the recovered original result.
				apply(t, m, options, 0)
				if err := platform.CheckInstallationReady(m.Paths.Root); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
	t.Run("corrupt-journal-is-unknown-not-success", func(t *testing.T) {
		m := testManager(t, f)
		apply(t, m, install, 0)
		writeTestFile(t, filepath.Join(m.Paths.Root, "journal.json"), []byte("broken"), 0600)
		result := apply(t, m, update, 6)
		if result.State != "unknown" {
			t.Fatal(result)
		}
	})
	t.Run("same-version-journal-cannot-forge-an-upgrade", func(t *testing.T) {
		m := testManager(t, f)
		apply(t, m, install, 0)
		state, err := readInstallation(m.Paths.Root, m.Host, m.Paths.Bin)
		if err != nil {
			t.Fatal(err)
		}
		id, err := randomID()
		if err != nil {
			t.Fatal(err)
		}
		journal := Journal{Format: 1, Action: "update", Stage: ".txn-" + id, Previous: state.Current, Next: state.Current}
		data, _ := json.Marshal(journal)
		writeTestFile(t, filepath.Join(m.Paths.Root, "journal.json"), data, 0600)
		result := apply(t, m, Options{Action: "update", PackageDir: f.firstDir, NoStart: true, Yes: true}, 6)
		if result.State != "unknown" {
			t.Fatal(result)
		}
	})
	t.Run("interrupted-backup-cleanup-is-replayable", func(t *testing.T) {
		m := testManager(t, f)
		apply(t, m, install, 0)
		m.checkpoint = func(point string) error {
			if point == "committed" {
				return errors.New("interrupted before cleanup")
			}
			return nil
		}
		apply(t, m, update, 7)
		m.checkpoint = nil
		root, err := os.OpenRoot(m.Paths.Root)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		journal, err := readJournal(root)
		if err != nil {
			t.Fatal(err)
		}
		journal.Cleanup = true
		if err := writeJSON(root, "journal.json", journal); err != nil {
			t.Fatal(err)
		}
		old := journal.Stage
		if runtime.GOOS == "windows" {
			old += "-old"
		}
		if err := root.Remove(filepath.Join(old, "RUNNING.md")); err != nil {
			t.Fatal(err)
		}
		apply(t, m, update, 0)
	})
	t.Run("failed-write-and-unverifiable-previous-keep-evidence", func(t *testing.T) {
		m := testManager(t, f)
		apply(t, m, install, 0)
		m.checkpoint = func(point string) error {
			if point == "preparing" {
				return syscall.ENOSPC
			}
			return nil
		}
		apply(t, m, update, 7)
		m.checkpoint = nil
		apply(t, m, update, 0)
		m = testManager(t, f)
		apply(t, m, install, 0)
		m.checkpoint = func(point string) error {
			if point == "switched" {
				return errors.New("interrupted")
			}
			return nil
		}
		apply(t, m, update, 7)
		m.checkpoint = nil
		root, err := os.OpenRoot(m.Paths.Root)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		journal, err := readJournal(root)
		if err != nil {
			t.Fatal(err)
		}
		old := journal.Stage
		if runtime.GOOS == "windows" {
			old += "-old"
		}
		writeTestFile(t, filepath.Join(m.Paths.Root, old, "RUNNING.md"), []byte("changed old programs"), 0644)
		result := apply(t, m, update, 6)
		if result.State != "unknown" {
			t.Fatal(result)
		}
		if _, err := root.Lstat("journal.json"); err != nil {
			t.Fatal("lost recovery evidence", err)
		}
	})
	t.Run("permissions-are-not-validation-success", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix file mode check")
		}
		m := testManager(t, f)
		if err := os.MkdirAll(filepath.Dir(m.Paths.Root), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Dir(m.Paths.Root), 0500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(filepath.Dir(m.Paths.Root), 0700)
		if file, err := os.Create(filepath.Join(filepath.Dir(m.Paths.Root), "permission-probe")); err == nil {
			file.Close()
			os.Remove(file.Name())
			t.Skip("host bypasses Unix permissions")
		}
		apply(t, m, install, 5)
	})
}
