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

	"fls-go/internal/app"
	"fls-go/internal/legacyimport"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

func runLegacyImport(ctx context.Context, args []string, out, stderr io.Writer) int {
	flags := flag.NewFlagSet("import-legacy", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	sourceDir := flags.String("source-dir", "", "legacy installation root")
	dataDir := flags.String("data-dir", "", "target fls-go runtime root")
	apply := flags.Bool("apply", false, "apply the previewed import")
	includeScripts := flags.Bool("include-scripts", false, "preview or import legacy script files in a separate resumable phase")
	includeLogs := flags.Bool("include-logs", false, "preview or import referenced legacy run logs in a separate resumable phase")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *sourceDir == "" || *dataDir == "" {
		fmt.Fprintln(stderr, "usage: fls-go import-legacy --source-dir PATH --data-dir PATH [--include-scripts] [--include-logs] [--apply]")
		return 2
	}
	cfg, err := app.ParseConfig([]string{"--data-dir", *dataDir})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	rootInfo, err := os.Lstat(cfg.DataDir)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		fmt.Fprintln(stderr, "target runtime root is missing or unsafe")
		return 1
	}
	databaseInfo, err := os.Lstat(filepath.Join(cfg.DataDir, "data", "panel.sqlite"))
	if err != nil || !databaseInfo.Mode().IsRegular() || databaseInfo.Mode()&os.ModeSymlink != 0 {
		fmt.Fprintln(stderr, "initialized target database was not found")
		return 1
	}
	lock, err := platform.AcquireLock(filepath.Join(cfg.DataDir, "instance.lock"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		if errors.Is(err, platform.ErrBusy) {
			return 6
		}
		return 1
	}
	defer lock.Close()
	root, err := os.OpenRoot(cfg.DataDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if cfg.InstallationRoot != "" {
		if err := platform.CheckInstallationReady(cfg.InstallationRoot); err != nil {
			root.Close()
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	err = lock.Verify(root, "instance.lock")
	root.Close()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	database, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer database.Close()
	var admins int
	if err = database.DB.QueryRowContext(ctx, "SELECT count(*) FROM auth_admin").Scan(&admins); err != nil || admins != 1 {
		fmt.Fprintln(stderr, legacyimport.ErrAccount)
		return 1
	}
	var report legacyimport.Report
	var scripts legacyimport.ScriptReport
	var logs legacyimport.FileReport
	if *includeScripts {
		scripts, err = legacyimport.PreviewScripts(ctx, database, *sourceDir, cfg.DataDir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if *includeLogs {
		logs, err = legacyimport.PreviewLogs(ctx, database, *sourceDir, cfg.DataDir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if *apply {
		report, err = legacyimport.Apply(ctx, database, *sourceDir)
	} else {
		report, err = legacyimport.Preview(ctx, database, *sourceDir)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *includeScripts {
		if *apply {
			scripts, err = legacyimport.ApplyScripts(ctx, database, *sourceDir, cfg.DataDir)
		}
		report.Scripts = &scripts
	}
	if *includeLogs {
		if *apply && err == nil {
			logs, err = legacyimport.ApplyLogs(ctx, database, *sourceDir, cfg.DataDir)
		}
		report.Logs = &logs
	}
	importErr := err
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if importErr != nil {
		fmt.Fprintln(stderr, importErr)
		return 1
	}
	return 0
}
