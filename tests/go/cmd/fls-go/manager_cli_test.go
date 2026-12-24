package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"fls-go/internal/platform"
)

func TestVersionAndUnsupportedCommands(t *testing.T) {
	var out, stderr bytes.Buffer
	if code := run(context.Background(), []string{"version", "--json"}, &out, &stderr); code != 0 {
		t.Fatal(code, stderr.String())
	}
	var value map[string]any
	if err := json.Unmarshal(out.Bytes(), &value); err != nil || value["version"] == "" {
		t.Fatal(out.String(), err)
	}
	if code := run(context.Background(), []string{"service"}, &out, &stderr); code != 2 {
		t.Fatalf("service accepted a missing action: %d", code)
	}
	for _, action := range []string{"install", "update", "uninstall", "update-status", "proot"} {
		if code := run(context.Background(), []string{action}, &out, &stderr); code != 2 {
			t.Errorf("%s accepted missing input or confirmation: %d", action, code)
		}
	}
	if code := run(context.Background(), []string{"version", "--invalid"}, &out, &stderr); code != 2 {
		t.Fatal("accepted invalid argument")
	}
}

func TestProotRejectsMismatchedActionArguments(t *testing.T) {
	for _, args := range [][]string{
		{"pack-module"}, {"inspect-module"}, {"install-module"}, {"module-status"}, {"module-supervise"}, {"module-stop"},
		{"pack-module", "--native-package-dir", "n", "--package-dir", "l", "--archive", "a", "--archive-sha256", "invalid", "--destination", "d"},
		{"pack-module", "--native-package-dir", "n", "--package-dir", "l", "--archive", "a", "--archive-sha256", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "--destination", "d", "--root", "unused"},
		{"inspect-module", "--archive", "a", "--module-dir", "d"}, {"install-module", "--archive", "a", "--module-dir", "d"},
		{"install-module", "--archive", "a", "--module-dir", "d", "--expected-deployment-sha256", "invalid"},
		{"module-status", "--module-dir", "d", "--root", "unused"}, {"module-stop", "--module-dir", "d", "--instance", "unused"},
		{"pack-runtime"}, {"unpack-runtime"},
		{"pack-runtime", "--source-dir", "r", "--archive", "a", "--architecture", "arm64"},
		{"pack-runtime", "--source-dir", "r", "--archive", "a", "--architecture", "aarch64", "--root", "unused"},
		{"unpack-runtime", "--archive", "a", "--destination", "d", "--architecture", "aarch64", "--archive-sha256", "invalid"},
		{"unpack-runtime", "--archive", "a", "--destination", "d", "--architecture", "aarch64"},
		{"prepare"}, {"prepare", "--archive", "archive.tar.gz"},
		{"prepare", "--package-dir", "p", "--archive", "a", "--checksums", "s"},
		{"install-runtime"}, {"install-runtime", "--source-dir", "runtime", "--archive", "archive"},
		{"upgrade-runtime"}, {"restore-runtime", "--source-dir", "runtime"}, {"discard-runtime-previous", "--source-dir", "runtime"},
		{"restore-runtime"}, {"restore-runtime", "--runtime-sha256", "invalid"}, {"discard-runtime-previous"},
		{"recover-runtime", "--source-dir", "runtime"}, {"runtime-status", "--runtime-sha256", "invalid"},
		{"supervise"}, {"stop"}, {"stop", "--instance", "not-an-instance"},
		{"status", "--instance", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, {"status", "--source-dir", "runtime"},
		{"status", "--listen", "127.0.0.1:5700"},
		{"status", "--json", "--json"},
		{"select-deployment"}, {"select-deployment", "--program-dir", "p", "--runtime-sha256", "invalid", "--expected-deployment-sha256", "none"},
		{"select-deployment", "--program-dir", "p", "--runtime-sha256", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"restore-deployment"}, {"restore-deployment", "--deployment-sha256", "invalid"},
		{"deployment-status", "--runtime-sha256", "invalid"}, {"supervise-deployment", "--program-dir", "p"},
		{"stop-current", "--instance", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, {"stop-current", "--program-dir", "p"},
		{"install-deployment"}, {"install-deployment", "--source-dir", "r", "--package-dir", "p"},
		{"install-deployment", "--source-dir", "r", "--expected-deployment-sha256", "current"},
		{"install-deployment", "--source-dir", "r", "--package-dir", "p", "--archive", "a", "--expected-deployment-sha256", "current"},
		{"install-deployment", "--source-dir", "r", "--package-dir", "p", "--expected-deployment-sha256", "invalid"},
		{"select-deployment", "--program-dir", "p", "--runtime-sha256", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "--expected-deployment-sha256", "current"},
		{"status", "-json"},
		{"stop", "--program-dir", "unused"}, {"status", "unexpected"},
	} {
		var out, stderr bytes.Buffer
		if code := run(context.Background(), append([]string{"proot"}, args...), &out, &stderr); code != 2 {
			t.Fatal("accepted mismatched proot arguments", args, code, out.String(), stderr.String())
		}
	}
}

func TestDatabaseArgumentFailuresAndBusy(t *testing.T) {
	for _, args := range [][]string{{}, {"list"}, {"verify"}, {"recover"}, {"verify", "--data-dir", "fixture", "--checkpoint", "a", "unexpected"}, {"verify", "--target-dir", "fixture"}, {"recover", "--data-dir", "fixture", "--checkpoint", "a", "--target-dir", "fixture"}} {
		var out, stderr bytes.Buffer
		arguments := append([]string{"database"}, args...)
		arguments = append(arguments, "--json")
		if code := run(context.Background(), arguments, &out, &stderr); code != 2 {
			t.Fatal(arguments, code, stderr.String())
		}
		var value databaseResult
		if err := json.Unmarshal(out.Bytes(), &value); err != nil || value.State != "failed" || value.Error == "" {
			t.Fatal("missing database error receipt", out.String(), err)
		}
	}
	root := t.TempDir()
	lock, err := platform.AcquireLock(filepath.Join(root, "instance.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	target := filepath.Join(t.TempDir(), "not-created")
	for _, action := range []string{"verify", "recover"} {
		args := []string{"database", action, "--data-dir", root, "--checkpoint", "01234567890123456789012345678901", "--json"}
		if action == "recover" {
			args = append(args, "--target-dir", target, "--yes")
		}
		var out, stderr bytes.Buffer
		if code := run(context.Background(), args, &out, &stderr); code != 6 {
			t.Fatal("database command accepted active source", code, out.String(), stderr.String())
		}
		var value databaseResult
		if err := json.Unmarshal(out.Bytes(), &value); err != nil || value.State != "busy" {
			t.Fatal(out.String(), err)
		}
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("busy recovery created target", err)
	}
}

func TestBusinessBackupRequiresExplicitInputsAndStoppedInstance(t *testing.T) {
	for _, args := range [][]string{{}, {"create"}, {"preview"}, {"restore", "--archive", "backup.zip", "--target-dir", "new-root"}} {
		var out, stderr bytes.Buffer
		arguments := append([]string{"backup"}, args...)
		arguments = append(arguments, "--json")
		if code := run(context.Background(), arguments, &out, &stderr); code != 2 {
			t.Fatal(arguments, code, stderr.String())
		}
		var value backupResult
		if err := json.Unmarshal(out.Bytes(), &value); err != nil || value.State != "failed" || value.Error == "" {
			t.Fatal(out.String(), err)
		}
	}
	root := t.TempDir()
	lock, err := platform.AcquireLock(filepath.Join(root, "instance.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	archive := filepath.Join(t.TempDir(), "backup.zip")
	var out, stderr bytes.Buffer
	if code := run(context.Background(), []string{"backup", "create", "--data-dir", root, "--output", archive, "--json"}, &out, &stderr); code != 6 {
		t.Fatal("backup ran while the instance lock was held", code, out.String(), stderr.String())
	}
	var value backupResult
	if err := json.Unmarshal(out.Bytes(), &value); err != nil || value.State != "busy" {
		t.Fatal(out.String(), err)
	}
	if _, err := os.Stat(archive); !os.IsNotExist(err) {
		t.Fatal("busy backup created an archive", err)
	}
}

func TestManagementJSONFailures(t *testing.T) {
	for _, item := range []struct {
		args   []string
		code   int
		state  string
		action string
	}{
		{[]string{"install", "--unknown", "--json"}, 2, "failed", "install"},
		{[]string{"update", "--package-dir", "synthetic", "--json"}, 2, "failed", "update"},
		{[]string{"service", "invalid", "--json"}, 2, "failed", "invalid"},
	} {
		var out, stderr bytes.Buffer
		if code := run(context.Background(), item.args, &out, &stderr); code != item.code {
			t.Fatal(item, code, stderr.String())
		}
		var value map[string]any
		if err := json.Unmarshal(out.Bytes(), &value); err != nil || value["state"] != item.state || value["action"] != item.action {
			t.Fatal(out.String(), err)
		}
	}
}
