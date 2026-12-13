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
	includeSettings := flags.Bool("include-settings", false, "preview or import supported runtime settings without overwriting target fields")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *sourceDir == "" || *dataDir == "" {
		fmt.Fprintln(stderr, "usage: fls-go import-legacy --source-dir PATH --data-dir PATH [--include-scripts] [--include-logs] [--include-settings] [--apply]")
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
	var settings legacyimport.SettingsReport
	inventory, err := legacyimport.Inspect(ctx, database, *sourceDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *includeSettings {
		settings, err = legacyimport.PreviewSettings(ctx, database, *sourceDir, cfg.DataDir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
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
	if *includeSettings {
		if *apply {
			settings, err = legacyimport.ApplySettings(ctx, database, *sourceDir, cfg.DataDir)
		}
		report.Settings = &settings
	}
	if *includeScripts {
		if *apply && err == nil {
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
	if inventory.SourceSHA256 != report.SourceSHA256 {
		importErr = errors.Join(importErr, errors.New("legacy source changed after inventory; source counts are not reconciled"))
		report.Warnings = append(report.Warnings, "Source inventory and JSON import digests differ; retain both reports and inspect the source before replaying.")
	}
	after, err := legacyimport.ReadTargetCounts(ctx, database)
	if err == nil {
		inventory.TargetAfter = &after
	} else {
		importErr = errors.Join(importErr, err)
	}
	report.Inventory = &inventory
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
