package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

// Offline smoke fixture: synthetic interrupted submission and retained history.
func seed() (any, error) {
	var input struct {
		DataDir  string `json:"data_dir"`
		TaskID   string `json:"task_id"`
		Revision int64  `json:"revision"`
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &input) != nil || !filepath.IsAbs(input.DataDir) || input.TaskID == "" {
		return nil, fmt.Errorf("invalid synthetic root")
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
	bulk := tasks.Bulk{Action: "copy", Items: []tasks.BulkItem{{ID: input.TaskID, Revision: input.Revision}}}
	intent, err := tasks.BulkIntent(bulk)
	if err != nil {
		return nil, err
	}
	req := operations.Request{Principal: "admin", RequestID: strings.Repeat("e", 32), Key: strings.Repeat("d", 32), Intent: intent}
	ops := operations.New(db)
	tx, err := db.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	claim, err := ops.ClaimTx(ctx, tx, req)
	if err != nil || !claim.Owner {
		return nil, fmt.Errorf("synthetic claim failed")
	}
	id, at := "job_synthetic_pending", time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO jobs(id,kind,operation_id,resource_type,status,version,created_at,updated_at,principal,input_json) VALUES(?,'tasks.bulk',?,'task_batch','queued',?,?,?,'admin',?)`, id, claim.Receipt.ID, strings.Repeat("a", 64), at, at, string(intent.Options))
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO job_submissions VALUES('admin',?,?)", claim.Receipt.ID, id); err != nil {
		return nil, err
	}
	result, _ := json.Marshal(map[string]string{"job_id": id})
	receipt, err := ops.AdvanceTx(ctx, tx, "admin", claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "accepted", Phase: "queue", ResourceID: &id, Result: result})
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO runs(id,task_id,task_name,command,source,status,slot_released,created_at) VALUES('run_synthetic_retained',?,'Retained snapshot','printf original','manual','success',1,?)`, input.TaskID, at)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{"job_id": id, "operation": receipt, "request_id": req.RequestID, "key": req.Key, "bulk": bulk}, nil
}

func main() {
	result, err := seed()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Cannot seed synthetic task evidence")
		os.Exit(2)
	}
	if json.NewEncoder(os.Stdout).Encode(result) != nil {
		os.Exit(2)
	}
}
