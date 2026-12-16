package manager

import (
	"errors"
	"reflect"
	"testing"
)

func TestCoordinateSystemUpdatePreservesServiceStateAndAvoidsUnsafeRestart(t *testing.T) {
	updateErr := errors.New("update failed")
	for _, test := range []struct {
		name       string
		applyErr   error
		canRestart bool
		want       []string
		wantActive bool
	}{
		{name: "success-restores-active-service", canRestart: false, want: []string{"status", "stop", "update", "install", "start"}, wantActive: true},
		{name: "failed-update-restores-verified-snapshot", applyErr: updateErr, canRestart: true, want: []string{"status", "stop", "update", "start"}, wantActive: true},
		{name: "failed-update-with-pending-transaction-stays-stopped", applyErr: updateErr, canRestart: false, want: []string{"status", "stop", "update"}, wantActive: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			active := true
			var actions []string
			control := func(action string) (ServiceResult, int) {
				actions = append(actions, action)
				switch action {
				case "status":
					state := "inactive"
					if active {
						state = "active"
					}
					return ServiceResult{State: state, Installed: true}, 0
				case "stop":
					active = false
					return ServiceResult{State: "inactive", Installed: true}, 0
				case "install":
					return ServiceResult{State: "inactive", Installed: true, Service: "systemd:fls-go.service"}, 0
				case "start":
					active = true
					return ServiceResult{State: "active", Installed: true}, 0
				default:
					t.Fatalf("unexpected service action %q", action)
					return ServiceResult{}, 2
				}
			}
			apply := func() error {
				actions = append(actions, "update")
				if active {
					t.Fatal("update ran while service was active")
				}
				return test.applyErr
			}
			registered, err := coordinateSystemUpdate(control, apply, func() bool { return test.canRestart })
			if test.applyErr != nil && !errors.Is(err, test.applyErr) {
				t.Fatalf("update error = %v, want %v", err, test.applyErr)
			}
			if test.applyErr == nil && err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actions, test.want) || active != test.wantActive {
				t.Fatalf("actions=%v active=%t, want actions=%v active=%t", actions, active, test.want, test.wantActive)
			}
			if test.applyErr == nil && registered.Service != "systemd:fls-go.service" {
				t.Fatal("service registration result was not returned:", registered)
			}
		})
	}
}
