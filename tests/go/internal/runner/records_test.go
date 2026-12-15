package runner

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

func TestEnvironmentKeysRespectPlatformCaseAndLayerOrder(t *testing.T) {
	for _, goos := range []string{"android", "linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			values := make(map[string]string)
			for _, layer := range []struct{ key, value string }{
				{"Path", "host"}, {"PATH", "global"}, {"path", "task"},
			} {
				values[environmentKey(layer.key, goos)] = layer.value
			}
			if goos == "windows" {
				if len(values) != 1 || values["PATH"] != "task" {
					t.Fatal("Windows environment duplicated case aliases", values)
				}
			} else if len(values) != 3 || values["Path"] != "host" || values["PATH"] != "global" || values["path"] != "task" {
				t.Fatal("POSIX environment lost case-sensitive keys", values)
			}
		})
	}
}

func TestEnvironmentReadsBothGlobalFormatsAndRejectsMisboundCiphertext(t *testing.T) {
	database, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := context.Background()
	t.Setenv("FLS_TEST_LAYER", "host")
	ops := operations.New(database)
	env := map[string]string{"FLS_TEST_LAYER": "task"}
	task, err := tasks.New(database, ops).Create(ctx, operations.Request{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("2", 32)}, tasks.Input{Name: "environment fixture", Command: "true", Env: &env})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{database: database}
	for _, sample := range []struct {
		name, id, field string
		tamper, invalid bool
	}{
		{"current", "FLS_TEST_LAYER", "value", false, false},
		{"legacy", "global", "FLS_TEST_LAYER", false, false},
		{"wrong current key", "OTHER_KEY", "value", false, true},
		{"wrong legacy key", "global", "OTHER_KEY", false, true},
		{"tampered", "global", "FLS_TEST_LAYER", true, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			ciphertext, err := database.SealSecret("environment", sample.id, sample.field, []byte("global"))
			if err != nil {
				t.Fatal(err)
			}
			if sample.tamper {
				ciphertext[len(ciphertext)-1] ^= 1
			}
			if _, err := database.DB.Exec("INSERT OR REPLACE INTO environment(key,value_cipher,revision,updated_at) VALUES(?,?,1,?)", "FLS_TEST_LAYER", ciphertext, "2026-12-15T00:00:00Z"); err != nil {
				t.Fatal(err)
			}
			for _, taskID := range []string{"no-task", *task.ResourceID} {
				tx, err := database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
				if err != nil {
					t.Fatal(err)
				}
				values, err := service.environment(ctx, tx, taskID, "")
				_ = tx.Rollback()
				if sample.invalid {
					if !errors.Is(err, operations.ErrCorrupt) {
						t.Fatalf("accepted invalid binding: %v", err)
					}
					continue
				}
				want := "FLS_TEST_LAYER=global"
				if taskID == *task.ResourceID {
					want = "FLS_TEST_LAYER=task"
				}
				found := false
				for _, value := range values {
					if value == want {
						found = true
					}
				}
				if err != nil || !found {
					t.Fatalf("environment overlay missing %q: %v", want, err)
				}
			}
		})
	}
}
