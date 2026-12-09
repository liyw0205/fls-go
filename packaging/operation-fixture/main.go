package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

// This smoke fixture seeds synthetic evidence only while the service is stopped.
func seed() (any, error) {
	var input struct {
		DataDir string `json:"data_dir"`
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &input) != nil || !filepath.IsAbs(input.DataDir) {
		return nil, fmt.Errorf("invalid synthetic data root")
	}
	lock, err := platform.AcquireLock(filepath.Join(input.DataDir, "instance.lock"))
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	root, err := os.OpenRoot(input.DataDir)
	if err != nil {
		return nil, err
	}
	err = lock.Verify(root, "instance.lock")
	root.Close()
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	db, err := store.Open(ctx, input.DataDir)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	s := operations.New(db)
	var initial int64
	if err := db.DB.QueryRow("SELECT revision FROM settings").Scan(&initial); err != nil {
		return nil, err
	}
	request := operations.Request{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("2", 32), Intent: operations.Intent{Kind: "settings.update", ResourceType: "settings", ResourceID: "panel", Revisions: map[string]int64{"panel": initial}, Options: json.RawMessage(`{"synthetic":true}`)}}
	calls := 0
	action := func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		calls++
		_, err := tx.ExecContext(ctx, "UPDATE settings SET revision=revision+1")
		result, _ := json.Marshal(map[string]any{"revision": initial + 1, "synthetic": true})
		return operations.Change{Result: result}, err
	}
	completed, err := s.Execute(ctx, request, action)
	if err != nil {
		return nil, err
	}
	alias := strings.Repeat("3", 32)
	request.RequestID = alias
	replay, err := s.Execute(ctx, request, action)
	if err != nil || calls != 1 || replay.Version != completed.Version {
		return nil, fmt.Errorf("synthetic action did not have one winner")
	}
	if _, err := db.DB.ExecContext(ctx, "UPDATE settings SET revision=revision+9"); err != nil {
		return nil, err
	}
	request.Principal, request.RequestID = "other", completed.RequestID
	foreign, err := s.Execute(ctx, request, func(context.Context, *sql.Tx) (operations.Change, error) {
		return operations.Change{}, nil
	})
	if err != nil {
		return nil, err
	}
	request.Principal, request.RequestID, request.Key = "admin", strings.Repeat("4", 32), strings.Repeat("5", 32)
	request.Intent.Kind = "synthetic.external"
	pending, err := s.Claim(ctx, request)
	if err != nil || !pending.Owner {
		return nil, fmt.Errorf("synthetic pending claim failed")
	}
	running, err := s.Advance(ctx, "admin", pending.Receipt.ID, pending.Receipt.Version, operations.Change{State: "running", Phase: "execute", Result: json.RawMessage(`{"completion_confirmed":false}`)})
	if err != nil {
		return nil, err
	}
	return map[string]any{"completed": completed, "pending": running, "foreign_id": foreign.ID, "alias": alias, "callbacks": calls, "current_revision": initial + 10}, nil
}

func main() {
	result, err := seed()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Cannot seed synthetic operation evidence")
		os.Exit(2)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		os.Exit(2)
	}
}
