package subscriptions

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/dependencies"
)

func manifestTool(t *testing.T, name, script string) string {
	t.Helper()
	bin := t.TempDir()
	tool := filepath.Join(bin, name)
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return tool
}

func (f *fixture) manifest(id string) (Manifest, ManifestInput) {
	f.t.Helper()
	p, err := f.service.Manifests(f.ctx, "admin", id)
	if err != nil || len(p.Items) != 1 {
		f.t.Fatalf("expected one manifest %+v %v", p, err)
	}
	m := p.Items[0]
	return m, ManifestInput{Path: m.Path, Digest: m.Digest, Environment: p.Environment, Confirmed: true}
}

func TestManifestInstallRetryAndReplay(t *testing.T) {
	f := manifestFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "first", map[string]string{"requirements.txt": "demo==1\n"})
	sub := f.create(f.input(fileURL(repo)))
	t.Setenv("FLS_PYTHON", manifestTool(t, "python-fixture", `
echo "$*" >> calls
test -e retry || { touch retry; exit 8; }
`))
	f.syncNow(sub.ID)
	_, in := f.manifest(sub.ID)
	if _, err := os.Stat(filepath.Join(f.dataDir, "calls")); !os.IsNotExist(err) {
		t.Fatal("preview ran installer")
	}
	wrong := in
	wrong.Environment = "chroot"
	if _, err := f.service.SubmitManifest(f.ctx, f.request(), sub.ID, wrong); !errors.Is(err, ErrManifestChanged) {
		t.Fatalf("environment change: %v", err)
	}
	request := f.request()
	first, err := f.service.SubmitManifest(f.ctx, request, sub.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if job := f.waitJob("admin", first.Job.ID); job.Status != "failed" || job.Code != "install_nonzero_exit" {
		t.Fatalf("failed install %+v", job)
	}
	m, _ := f.manifest(sub.ID)
	if m.Job == nil || m.Job.Status != "failed" || m.Job.RequestID != request.RequestID || m.Installed {
		t.Fatalf("failed attempt %+v", m)
	}
	request = f.request()
	second, err := f.service.SubmitManifest(f.ctx, request, sub.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if job := f.waitJob("admin", second.Job.ID); job.Status != "succeeded" {
		t.Fatalf("retry %+v", job)
	}
	m, _ = f.manifest(sub.ID)
	if !m.Installed || m.Changed || m.Job == nil || !strings.Contains(string(m.Job.Progress), `"complete"`) {
		t.Fatalf("success %+v", m)
	}
	if other, err := f.service.Manifests(f.ctx, "another", sub.ID); err != nil || !other.Items[0].Installed || other.Items[0].Job != nil {
		t.Fatalf("principal isolation %+v %v", other, err)
	}
	if replay, err := f.service.SubmitManifest(f.ctx, request, sub.ID, in); err != nil || replay.Job.ID != second.Job.ID {
		t.Fatalf("replay %+v %v", replay, err)
	}
	if _, err := f.service.SubmitManifest(f.ctx, f.request(), sub.ID, in); !errors.Is(err, ErrManifestInstalled) {
		t.Fatalf("duplicate install: %v", err)
	}
	commitRepo(t, repo, "update", map[string]string{"requirements.txt": "demo==2\n"})
	f.syncNow(sub.ID)
	m, _ = f.manifest(sub.ID)
	if !m.Changed || m.Installed {
		t.Fatalf("expected change: %+v", m)
	}
	if _, err := f.service.SubmitManifest(f.ctx, f.request(), sub.ID, in); !errors.Is(err, ErrManifestChanged) {
		t.Fatalf("stale approval: %v", err)
	}
	calls, err := os.ReadFile(filepath.Join(f.dataDir, "calls"))
	if err != nil || strings.Count(string(calls), "\n") != 2 || strings.Count(string(calls), "-- demo==1") != 2 {
		t.Fatalf("installer calls %s %v", calls, err)
	}
}

func TestManifestCancelProgressAndLock(t *testing.T) {
	f := manifestFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "first", map[string]string{"requirements.txt": "demo\n"})
	sub := f.create(f.input(fileURL(repo)))
	f.syncNow(sub.ID)
	t.Setenv("FLS_PYTHON", manifestTool(t, "python-fixture", "touch started\nexec sleep 30\n"))
	_, in := f.manifest(sub.ID)
	sent, err := f.service.SubmitManifest(f.ctx, f.request(), sub.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(f.dataDir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("installer did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	m, _ := f.manifest(sub.ID)
	if m.Job == nil || m.Job.Status != "running" || !strings.Contains(string(m.Job.Progress), `"installing"`) {
		t.Fatalf("progress %+v", m.Job)
	}
	if _, err := f.service.SubmitManifest(f.ctx, f.request(), sub.ID, in); !errors.Is(err, ErrInstallActive) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := f.service.SubmitSync(f.ctx, f.request(), sub.ID, time.Time{}); !errors.Is(err, ErrActive) {
		t.Fatalf("concurrent sync: %v", err)
	}
	if _, err := f.service.manifests.SubmitPackage(f.ctx, f.queue, f.request(), "install", "demo"); !errors.Is(err, dependencies.ErrInstallActive) {
		t.Fatalf("concurrent pip: %v", err)
	}
	if _, err := f.queue.Cancel(f.ctx, f.request(), sent.Job.ID, m.Job.Version); err != nil {
		t.Fatal(err)
	}
	if job := f.waitJob("admin", sent.Job.ID); job.Status != "partial" || job.Code != "install_cancelled" {
		t.Fatalf("cancel outcome: %+v", job)
	}
	m, _ = f.manifest(sub.ID)
	if m.Job == nil || m.Job.Code != "install_cancelled" || m.Installed {
		t.Fatalf("cancelled: %+v", m)
	}
}

func TestManifestNodeInstallsIntoScriptTree(t *testing.T) {
	f := manifestFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "first", map[string]string{"scripts/package.json": `{"dependencies":{"example":"1.0.0"},"scripts":{"postinstall":"exit 7"}}`, "scripts/.npmrc": "badconfig=true"})
	sub := f.create(f.input(fileURL(repo)))
	f.syncNow(sub.ID)
	manifestTool(t, "npm", `
test "$1" = --prefix
case "$*" in *--ignore-scripts*) ;; *) exit 9;; esac
test ! -e "$2/.npmrc"
mkdir -p "$2/node_modules/example"
cp "$2/package.json" "$2/node_modules/example/installed.json"
`)
	_, in := f.manifest(sub.ID)
	sent, err := f.service.SubmitManifest(f.ctx, f.request(), sub.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if job := f.waitJob("admin", sent.Job.ID); job.Status != "succeeded" {
		t.Fatalf("node: %+v", job)
	}
	body, err := os.ReadFile(filepath.Join(f.dataDir, "scripts", sub.TargetDir, "scripts/node_modules/example/installed.json"))
	if err != nil || !strings.Contains(string(body), "example") || strings.Contains(string(body), "postinstall") {
		t.Fatalf("published %s %v", body, err)
	}
	commitRepo(t, repo, "update Node dependency", map[string]string{"scripts/package.json": `{"dependencies":{"example":"2.0.0"}}`})
	f.syncNow(sub.ID)
	m, in := f.manifest(sub.ID)
	if !m.Changed || m.Installed {
		t.Fatalf("expected changed Node manifest: %+v", m)
	}
	sent, err = f.service.SubmitManifest(f.ctx, f.request(), sub.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if job := f.waitJob("admin", sent.Job.ID); job.Status != "succeeded" {
		t.Fatalf("replace Node modules: %+v", job)
	}
	body, err = os.ReadFile(filepath.Join(f.dataDir, "scripts", sub.TargetDir, "scripts/node_modules/example/installed.json"))
	if err != nil || !strings.Contains(string(body), "2.0.0") {
		t.Fatalf("updated package %s %v", body, err)
	}
}

func TestManifestExcludesSymlinksAndTraversal(t *testing.T) {
	f := manifestFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "first", map[string]string{"requirements.txt": "demo==1\n"})
	sub := f.create(f.input(fileURL(repo)))
	f.syncNow(sub.ID)
	_, in := f.manifest(sub.ID)
	base := filepath.Join(f.dataDir, "scripts", sub.TargetDir)
	if err := os.Symlink("requirements.txt", filepath.Join(base, "package.json")); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	if err := os.Symlink(".", filepath.Join(base, "scripts")); err != nil {
		t.Fatal(err)
	}
	if m, _ := f.manifest(sub.ID); m.Path != "requirements.txt" {
		t.Fatalf("unexpected symlink preview: %+v", m)
	}
	in.Path = "scripts/../requirements.txt"
	if _, err := f.service.SubmitManifest(f.ctx, f.request(), sub.ID, in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unexpected traversal approval: %v", err)
	}
}

func manifestFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	if err := os.MkdirAll(filepath.Join(f.dataDir, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	d, err := dependencies.New(f.database, f.receipts, f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := f.queue.Register(dependencies.PackageKind, d.PackageHandler); err != nil {
		t.Fatal(err)
	}
	if err := f.service.RegisterManifests(d); err != nil {
		t.Fatal(err)
	}
	f.start()
	return f
}

func TestManifestPreviewOnlyAndValidation(t *testing.T) {
	f := manifestFixture(t)
	repo := newRepo(t)
	commitRepo(t, repo, "manifests", map[string]string{
		"requirements.txt":                      "# comment\nrequests >= 2, < 3 # inline\n",
		"scripts/package.json":                  `{"dependencies":{"@scope/thing":"^1.0.0"},"devDependencies":{"dev":"*"},"scripts":{"install":"echo secret"}}`,
		"scripts/requirements.txt":              "--index-url https://secret@example.test\n",
		"package.json":                          `{"dependencies":{"unsafe":"file:secret"}}`,
		"scripts/node_modules/bad/package.json": "{}",
	})
	sub := f.create(f.input(fileURL(repo)))
	preview := func() ManifestPage {
		page, err := f.service.Manifests(f.ctx, "admin", sub.ID)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	if len(preview().Items) != 0 {
		t.Fatal("unsynced subscription has manifests")
	}
	f.syncNow(sub.ID)
	p := preview()
	if len(p.Items) != 4 || p.Environment != "host" {
		t.Fatalf("preview %+v", p)
	}
	encoded, _ := json.Marshal(p)
	if strings.Contains(string(encoded), "secret") {
		t.Fatalf("untrusted content leaked: %s", encoded)
	}
	for _, item := range p.Items {
		if item.Job != nil || item.Installed || item.Changed {
			t.Fatalf("unexpected installation: %+v", item)
		}
		in := ManifestInput{Path: item.Path, Digest: item.Digest, Environment: p.Environment}
		if _, err := f.service.SubmitManifest(f.ctx, f.request(), sub.ID, in); !errors.Is(err, ErrInvalid) {
			t.Fatalf("missing confirmation: %v", err)
		}
		switch item.Path {
		case "scripts/package.json":
			if strings.Join(item.Packages, ",") != "@scope/thing@^1.0.0" {
				t.Fatalf("Node preview: %+v", item)
			}
		case "requirements.txt":
			if strings.Join(item.Packages, ",") != "requests>=2,<3" {
				t.Fatalf("Python preview: %+v", item)
			}
		default:
			in.Confirmed = true
			if _, err := f.service.SubmitManifest(f.ctx, f.request(), sub.ID, in); !errors.Is(err, ErrInvalid) || item.Issue == "" {
				t.Fatalf("unsafe spec: %+v / %v", item, err)
			}
		}
	}
}
