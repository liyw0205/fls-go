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

type backupResult struct {
	Action   string                `json:"action"`
	State    string                `json:"state"`
	Archive  string                `json:"archive,omitempty"`
	Target   string                `json:"target,omitempty"`
	Manifest *store.BusinessBackup `json:"manifest,omitempty"`
	Error    string                `json:"error,omitempty"`
}

func backupCommand(args []string, out, stderr io.Writer) int {
	jsonOutput := false
	for _, arg := range args {
		if arg == "--json" || arg == "--json=true" {
			jsonOutput = true
		}
	}
	result := backupResult{Action: "backup", State: "failed"}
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
			fmt.Fprintf(out, "backup %s: archive=%s target=%s\n", result.State, result.Archive, result.Target)
		}
		return code
	}
	if len(args) == 0 || args[0] != "create" && args[0] != "preview" && args[0] != "restore" {
		return report(2, errors.New("expected backup create, preview, or restore"))
	}
	action := args[0]
	result.Action += "_" + action
	flags := flag.NewFlagSet(result.Action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dataDir := flags.String("data-dir", "", "source runtime root")
	archive := flags.String("archive", "", "backup archive")
	output := flags.String("output", "", "new backup archive path")
	target := flags.String("target-dir", "", "new restore runtime root")
	yes := flags.Bool("yes", false, "confirm isolated restore")
	flags.BoolVar(&jsonOutput, "json", jsonOutput, "JSON output")
	if err := flags.Parse(args[1:]); err != nil {
		return report(2, err)
	}
	if flags.NArg() != 0 {
		return report(2, errors.New("unexpected backup arguments"))
	}
	var err error
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	var manifest store.BusinessBackup
	switch action {
	case "create":
		if *dataDir == "" || *output == "" || *archive != "" || *target != "" || *yes {
			return report(2, errors.New("create requires only --data-dir and --output; stop the service before creating a backup"))
		}
		result.Archive, err = filepath.Abs(*output)
		if err == nil {
			manifest, err = store.CreateBusinessBackup(ctx, *dataDir, result.Archive)
		}
	case "preview":
		if *archive == "" || *dataDir != "" || *output != "" || *target != "" || *yes {
			return report(2, errors.New("preview requires only --archive"))
		}
		result.Archive, err = filepath.Abs(*archive)
		if err == nil {
			manifest, err = store.PreviewBusinessBackup(ctx, result.Archive)
		}
	case "restore":
		if *archive == "" || *target == "" || !*yes || *dataDir != "" || *output != "" {
			return report(2, errors.New("restore requires --archive, --target-dir, and --yes; target must be a new path"))
		}
		result.Archive, err = filepath.Abs(*archive)
		if err == nil {
			result.Target, err = filepath.Abs(*target)
		}
		if err == nil {
			manifest, err = store.RestoreBusinessBackup(ctx, result.Archive, result.Target)
		}
	}
	if err != nil {
		code := 7
		if errors.Is(err, store.ErrBusinessBackupPublished) {
			result.State = "unknown"
			result.Manifest = &manifest
		} else if errors.Is(err, platform.ErrBusy) {
			code, result.State = 6, "busy"
		} else if errors.Is(err, os.ErrPermission) {
			code = 5
		}
		return report(code, err)
	}
	result.State = "success"
	result.Manifest = &manifest
	return report(0, nil)
}
