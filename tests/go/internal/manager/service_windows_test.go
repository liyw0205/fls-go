//go:build windows

package manager

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

func TestWindowsServiceIdentityAndCommandAreBoundToInstallation(t *testing.T) {
	installation := &Installation{Root: `C:\Program Files\fls-go`, Data: `C:\ProgramData\fls-go`}
	config, executable := windowsServiceConfig(installation)
	if config.ServiceStartName != windowsServiceIdentity || config.StartType == 0 || config.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED || windowsServiceSID() != "S-1-5-80-2281177520-1817808937-2227785860-4028490419-86260433" {
		t.Fatal(config)
	}
	want := `"C:\Program Files\fls-go\current\fls-go.exe" serve --data-dir "C:\ProgramData\fls-go"`
	if got := expectedWindowsServiceCommand(executable, installation.Data); got != want {
		t.Fatalf("service command=%q want=%q", got, want)
	}
	if got := filepath.Clean(executable); got != `C:\Program Files\fls-go\current\fls-go.exe` {
		t.Fatal(got)
	}
}

func TestWindowsServiceStateMapping(t *testing.T) {
	for state, want := range map[svc.State]string{
		svc.Stopped:      "inactive",
		svc.Running:      "active",
		svc.StartPending: "activating",
		svc.StopPending:  "deactivating",
	} {
		if got := windowsServiceState(state); got != want {
			t.Fatalf("state %d=%q want=%q", state, got, want)
		}
	}
}
