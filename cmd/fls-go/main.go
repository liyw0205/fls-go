package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"fls-go/internal/app"
	"fls-go/internal/buildinfo"
	"fls-go/internal/platform"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(out, "fls-go serve [--listen HOST:PORT] [--data-dir PATH]\nfls-go version [--json]\nfls-go auth migrate [--data-dir PATH] [--input-stdin]\nfls-go import-legacy --source-dir PATH --data-dir PATH [--include-scripts] [--include-logs] [--include-settings] [--apply]")
		return 0
	}
	if args[0] == "version" {
		if len(args) == 2 && args[1] == "--json" {
			if err := json.NewEncoder(out).Encode(buildinfo.Current()); err != nil {
				return 1
			}
			return 0
		}
		if len(args) != 1 {
			fmt.Fprintln(stderr, "invalid version arguments")
			return 2
		}
		fmt.Fprintln(out, buildinfo.Current().Version)
		return 0
	}
	if args[0] == "auth" {
		return runAuth(ctx, args[1:], os.Stdin, out, stderr)
	}
	if args[0] == "import-legacy" {
		return runLegacyImport(ctx, args[1:], out, stderr)
	}
	if args[0] != "serve" {
		fmt.Fprintln(stderr, "unknown command")
		return 2
	}
	if windowsServiceMode() {
		return runWindowsService(args, stderr)
	}
	cfg, err := app.ParseConfig(args[1:])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	err = app.Run(ctx, cfg, slog.New(slog.NewJSONHandler(stderr, nil)))
	if err != nil {
		fmt.Fprintln(stderr, err)
		if errors.Is(err, platform.ErrBusy) {
			return 6
		}
		return 1
	}
	return 0
}
