package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"fls-go/internal/platform"
	"fls-go/internal/store"
)

type databaseResult struct {
	Action     string                     `json:"action"`
	State      string                     `json:"state"`
	DataDir    string                     `json:"data_dir,omitempty"`
	TargetDir  string                     `json:"target_dir,omitempty"`
	Checkpoint *store.MigrationCheckpoint `json:"checkpoint,omitempty"`
	Error      string                     `json:"error,omitempty"`
}

func databaseCommand(args []string, out, stderr io.Writer) int {
	jsonOutput := false
	for _, arg := range args {
		if arg == "--json" || arg == "--json=true" {
			jsonOutput = true
		}
	}
	result := databaseResult{Action: "database", State: "failed"}
	report := func(code int, err error) int {
		if err != nil {
			result.Error = err.Error()
		}
		if jsonOutput {
			if err := json.NewEncoder(out).Encode(result); err != nil {
				return 1
			}
		} else if code != 0 {
			fmt.Fprintln(stderr, result.Error)
		} else {
			fmt.Fprintf(out, "%s success: checkpoint=%s; schema=%d; target=%s\n", result.Action, result.Checkpoint.ID, result.Checkpoint.FromSchema, result.TargetDir)
		}
		return code
	}
	if len(args) == 0 || args[0] != "verify" && args[0] != "recover" {
		return report(2, errors.New("expected database verify or recover"))
	}
	result.Action += "_" + args[0]
	flags := flag.NewFlagSet(result.Action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dataDir := flags.String("data-dir", "", "source runtime root")
	id := flags.String("checkpoint", "", "migration checkpoint ID")
	flags.BoolVar(&jsonOutput, "json", jsonOutput, "JSON output")
	var target string
	var yes bool
	if args[0] == "recover" {
		flags.StringVar(&target, "target-dir", "", "new runtime root")
		flags.BoolVar(&yes, "yes", false, "confirm isolated recovery")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return report(2, err)
	}
	if flags.NArg() != 0 || *dataDir == "" || *id == "" || args[0] == "recover" && (target == "" || !yes) {
		return report(2, errors.New("explicit --data-dir and --checkpoint are required; recover also requires --target-dir and --yes"))
	}
	var err error
	result.DataDir, err = filepath.Abs(*dataDir)
	if err != nil {
		return report(2, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var checkpoint store.MigrationCheckpoint
	if args[0] == "verify" {
		checkpoint, err = store.VerifyMigrationCheckpoint(ctx, result.DataDir, *id)
	} else {
		result.TargetDir, err = filepath.Abs(target)
		if err == nil {
			checkpoint, err = store.RecoverMigrationCheckpoint(ctx, result.DataDir, *id, result.TargetDir)
		}
	}
	if err != nil {
		code := 7
		if errors.Is(err, platform.ErrBusy) {
			code, result.State = 6, "busy"
		} else if errors.Is(err, os.ErrPermission) {
			code = 5
		}
		return report(code, err)
	}
	result.State, result.Checkpoint = "success", &checkpoint
	return report(0, nil)
}
