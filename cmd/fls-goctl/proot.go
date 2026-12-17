package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"fls-go/internal/manager"
	"fls-go/internal/platform"
	"fls-go/internal/prootruntime"
)

func prootCommand(args []string, out, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "expected proot prepare, install-runtime, upgrade-runtime, restore-runtime, discard-runtime-previous, supervise, status or stop")
		return 2
	}
	seen := make(map[string]bool)
	for _, argument := range args[1:] {
		if strings.HasPrefix(argument, "-") && !strings.HasPrefix(argument, "--") {
			fmt.Fprintln(stderr, "use long option names")
			return 2
		}
		if strings.HasPrefix(argument, "--") {
			name := strings.TrimPrefix(strings.SplitN(argument, "=", 2)[0], "--")
			if seen[name] {
				fmt.Fprintln(stderr, "duplicate option: --"+name)
				return 2
			}
			seen[name] = true
		}
	}
	flags := flag.NewFlagSet("proot", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "/data/adb/fls-go", "independent runtime and data root")
	runtimeDir := flags.String("runtime-dir", "", "prepared native proot and Linux rootfs directory")
	program := flags.String("program-dir", "", "verified Linux fls-go program directory")
	listen := flags.String("listen", "127.0.0.1:5700", "loopback listen address")
	id := flags.String("instance", "", "original runtime instance for stop")
	packageDir := flags.String("package-dir", "", "verified unpacked Linux release directory")
	sourceDir := flags.String("source-dir", "", "assembled and verified native proot runtime directory")
	archive := flags.String("archive", "", "offline Linux release archive")
	checksums := flags.String("checksums", "", "SHA256SUMS for the archive")
	jsonOutput := flags.Bool("json", false, "JSON result")
	if len(args) == 0 || flags.Parse(args[1:]) != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "expected proot prepare, install-runtime, upgrade-runtime, restore-runtime, discard-runtime-previous, supervise, status or stop with valid arguments")
		return 2
	}
	allowed := map[string]bool{"root": true, "json": true}
	switch args[0] {
	case "prepare":
		for _, name := range []string{"package-dir", "archive", "checksums"} {
			allowed[name] = true
		}
	case "install-runtime":
		allowed["source-dir"] = true
	case "upgrade-runtime":
		allowed["source-dir"] = true
	case "restore-runtime", "discard-runtime-previous":
	case "supervise":
		for _, name := range []string{"runtime-dir", "program-dir", "listen"} {
			allowed[name] = true
		}
	case "stop":
		allowed["instance"] = true
	case "status":
	default:
		fmt.Fprintln(stderr, "expected proot prepare, install-runtime, upgrade-runtime, restore-runtime, discard-runtime-previous, supervise, status or stop")
		return 2
	}
	invalid := false
	flags.Visit(func(f *flag.Flag) { invalid = invalid || !allowed[f.Name] })
	if invalid {
		fmt.Fprintln(stderr, "unexpected flag for this proot action")
		return 2
	}
	if args[0] == "prepare" {
		if *packageDir != "" && (*archive != "" || *checksums != "") || *packageDir == "" && (*archive == "" || *checksums == "") {
			fmt.Fprintln(stderr, "provide --package-dir or --archive with --checksums")
			return 2
		}
		result, err := prootruntime.Prepare(*root, *packageDir, *archive, *checksums)
		code := prootExitCode(err)
		if err != nil && result.State == "" {
			result.State, result.Error = "failed", err.Error()
		}
		if *jsonOutput {
			if err := json.NewEncoder(out).Encode(result); err != nil {
				return 1
			}
		} else if err != nil {
			fmt.Fprintln(stderr, result.State+": "+err.Error())
		} else {
			fmt.Fprintln(out, "prepared "+result.Version+": "+result.ProgramDir)
		}
		return code
	}
	if args[0] == "install-runtime" || args[0] == "upgrade-runtime" || args[0] == "restore-runtime" || args[0] == "discard-runtime-previous" {
		var result prootruntime.RuntimeInstallation
		var err error
		switch args[0] {
		case "install-runtime":
			if *sourceDir == "" {
				fmt.Fprintln(stderr, "provide --source-dir for an assembled runtime")
				return 2
			}
			result, err = prootruntime.InstallRuntime(*root, *sourceDir)
		case "upgrade-runtime":
			if *sourceDir == "" {
				fmt.Fprintln(stderr, "provide --source-dir for an assembled runtime")
				return 2
			}
			result, err = prootruntime.UpgradeRuntime(*root, *sourceDir)
		case "restore-runtime":
			result, err = prootruntime.RestoreRuntime(*root)
		case "discard-runtime-previous":
			result, err = prootruntime.DiscardPreviousRuntime(*root)
		}
		code := prootExitCode(err)
		if err != nil && result.State == "" {
			result.State, result.Error = "failed", err.Error()
		}
		if *jsonOutput {
			if err := json.NewEncoder(out).Encode(result); err != nil {
				return 1
			}
		} else if err != nil {
			fmt.Fprintln(stderr, result.State+": "+err.Error())
		} else if args[0] == "install-runtime" {
			fmt.Fprintf(out, "installed %s runtime: %s\n", result.Architecture, result.RuntimeDir)
		} else if args[0] == "upgrade-runtime" {
			fmt.Fprintf(out, "upgraded %s runtime: %s (previous: %s)\n", result.Architecture, result.RuntimeDir, result.PreviousRuntimeDir)
		} else if args[0] == "restore-runtime" {
			fmt.Fprintf(out, "restored runtime: %s (previous: %s)\n", result.RuntimeDir, result.PreviousRuntimeDir)
		} else {
			fmt.Fprintf(out, "discarded previous runtime; active: %s\n", result.RuntimeDir)
		}
		return code
	}
	var result prootruntime.Result
	var err error
	switch args[0] {
	case "supervise":
		if *runtimeDir == "" {
			*runtimeDir = filepath.Join(*root, "runtime")
		}
		if *program == "" {
			fmt.Fprintln(stderr, "provide --program-dir for a prepared Linux package")
			return 2
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		// Process output stays in the caller's log, not in the JSON status stream.
		config := prootruntime.Config{Root: *root, RuntimeDir: *runtimeDir, ProgramDir: *program, Listen: *listen}
		spec, version, specErr := config.Process(os.Stderr)
		if specErr != nil {
			err = specErr
		} else {
			result, err = prootruntime.Supervise(ctx, *root, config.Listen, version, spec)
		}
	case "status", "stop":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		result, err = prootruntime.Control(ctx, *root, args[0], *id)
	}
	code := prootExitCode(err)
	if err != nil {
		if result.State == "" {
			result.State, result.Error = "failed", err.Error()
		} else if result.Error == "" {
			result.Error = err.Error()
		}
	}
	if *jsonOutput {
		if err := json.NewEncoder(out).Encode(result); err != nil {
			return 1
		}
	} else if err != nil {
		fmt.Fprintln(stderr, result.State+": "+err.Error())
	} else {
		fmt.Fprintf(out, "%s: instance=%s; tree_released=%t\n", result.State, result.InstanceID, result.TreeReleased)
	}
	return code
}

func prootExitCode(err error) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, prootruntime.ErrArguments) {
		return 2
	}
	if errors.Is(err, prootruntime.ErrUnsupported) {
		return 4
	}
	if errors.Is(err, os.ErrPermission) {
		return 5
	}
	if errors.Is(err, platform.ErrBusy) {
		return 6
	}
	var failure *manager.Failure
	if errors.As(err, &failure) {
		return failure.Code
	}
	return 3
}
