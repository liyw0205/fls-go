package main

import (
	"context"
	"encoding/hex"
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

const prootActions = "expected proot prepare, install-runtime, upgrade-runtime, runtime-status, recover-runtime, restore-runtime, discard-runtime-previous, supervise, status or stop"

func prootCommand(args []string, out, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, prootActions)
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
	targetSHA := flags.String("runtime-sha256", "", "target runtime manifest SHA-256 for restore")
	previousSHA := flags.String("previous-sha256", "", "previous runtime manifest SHA-256 confirmed for discard")
	archive := flags.String("archive", "", "offline Linux release archive")
	checksums := flags.String("checksums", "", "SHA256SUMS for the archive")
	jsonOutput := flags.Bool("json", false, "JSON result")
	if len(args) == 0 || flags.Parse(args[1:]) != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, prootActions+" with valid arguments")
		return 2
	}
	allowed := map[string]bool{"root": true, "json": true}
	maintenance := false
	switch args[0] {
	case "prepare":
		for _, name := range []string{"package-dir", "archive", "checksums"} {
			allowed[name] = true
		}
	case "install-runtime", "upgrade-runtime":
		maintenance = true
		allowed["source-dir"] = true
	case "restore-runtime":
		maintenance = true
		allowed["runtime-sha256"] = true
	case "discard-runtime-previous":
		maintenance = true
		allowed["previous-sha256"] = true
	case "runtime-status", "recover-runtime":
		maintenance = true
	case "supervise":
		for _, name := range []string{"runtime-dir", "program-dir", "listen"} {
			allowed[name] = true
		}
	case "stop":
		allowed["instance"] = true
	case "status":
	default:
		fmt.Fprintln(stderr, prootActions)
		return 2
	}
	invalid := false
	flags.Visit(func(f *flag.Flag) { invalid = invalid || !allowed[f.Name] })
	if invalid {
		fmt.Fprintln(stderr, "unexpected flag for this proot action")
		return 2
	}
	if args[0] == "restore-runtime" || args[0] == "discard-runtime-previous" {
		value, name := *targetSHA, "runtime-sha256"
		if args[0] == "discard-runtime-previous" {
			value, name = *previousSHA, "previous-sha256"
		}
		if _, err := hex.DecodeString(value); err != nil || len(value) != 64 || strings.ToLower(value) != value {
			fmt.Fprintln(stderr, "provide --"+name+" with the original lowercase manifest SHA-256")
			return 2
		}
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
	if maintenance {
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
			result, err = prootruntime.RestoreRuntime(*root, *targetSHA)
		case "discard-runtime-previous":
			result, err = prootruntime.DiscardPreviousRuntime(*root, *previousSHA)
		case "runtime-status":
			result, err = prootruntime.RuntimeStatus(*root)
		case "recover-runtime":
			result, err = prootruntime.RecoverRuntime(*root)
		}
		code := prootExitCode(err)
		if err != nil {
			if result.State != "unknown" {
				result.State = "failed"
			}
			result.Error = err.Error()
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
		} else if args[0] == "discard-runtime-previous" {
			fmt.Fprintf(out, "discarded previous runtime; active: %s\n", result.RuntimeDir)
		} else {
			fmt.Fprintf(out, "%s: runtime_sha256=%s; previous_runtime_sha256=%s; recovery_required=%t\n", result.State, result.RuntimeSHA256, result.PreviousSHA256, result.RecoveryRequired)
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
		result, err = prootruntime.SuperviseConfig(ctx, config, os.Stderr)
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
