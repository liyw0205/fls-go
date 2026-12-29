package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"fls-go/internal/prootruntime"
)

func prootModuleCommand(args []string, out, stderr io.Writer) int {
	flags := flag.NewFlagSet("proot module", flag.ContinueOnError)
	flags.SetOutput(stderr)
	options := prootruntime.ModuleOptions{}
	flags.StringVar(&options.NativePackageDir, "native-package-dir", "", "complete Android arm64 program package")
	flags.StringVar(&options.PackageDir, "package-dir", "", "same-identity complete Linux arm64 program package")
	flags.StringVar(&options.Archive, "archive", "", "runtime transport (pack) or module ZIP (install/inspect)")
	flags.StringVar(&options.ArchiveSHA256, "archive-sha256", "", "original runtime transport SHA-256")
	flags.StringVar(&options.Destination, "destination", "", "new module ZIP path")
	flags.StringVar(&options.ModuleDir, "module-dir", "", "private module installation directory")
	flags.StringVar(&options.Root, "root", "/data/adb/fls-go", "independent runtime and data root")
	flags.StringVar(&options.ExpectedSHA256, "expected-deployment-sha256", "", "original deployment SHA-256, none or current")
	flags.StringVar(&options.Listen, "listen", "", "panel listen address; omitted preserves existing")
	local := flags.Bool("local", false, "allow access only from this device")
	jsonOutput := flags.Bool("json", false, "JSON result")
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 {
		return 2
	}
	allowed := map[string]bool{"json": true}
	valid := true
	switch args[0] {
	case "pack-module":
		for _, name := range []string{"native-package-dir", "package-dir", "archive", "archive-sha256", "destination"} {
			allowed[name] = true
		}
		valid = options.NativePackageDir != "" && options.PackageDir != "" && options.Archive != "" && options.Destination != "" && validProotSHA256(options.ArchiveSHA256)
	case "inspect-module":
		allowed["archive"] = true
		valid = options.Archive != ""
	case "install-module":
		for _, name := range []string{"archive", "module-dir", "root", "expected-deployment-sha256", "listen", "local"} {
			allowed[name] = true
		}
		valid = options.Archive != "" && options.ModuleDir != "" && (options.ExpectedSHA256 == "current" || options.ExpectedSHA256 == "none" || validProotSHA256(options.ExpectedSHA256))
	default:
		allowed["module-dir"] = true
		valid = options.ModuleDir != ""
	}
	flags.Visit(func(f *flag.Flag) { valid = valid && allowed[f.Name] && !(*local && f.Name == "listen") })
	if !valid {
		fmt.Fprintln(stderr, "missing or mismatched proot module arguments")
		return 2
	}
	if *local {
		options.Listen = "local"
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var result prootruntime.ModuleResult
	var err error
	switch args[0] {
	case "pack-module":
		result, err = prootruntime.PackModule(ctx, options)
	case "inspect-module":
		result, err = prootruntime.InspectModule(ctx, options.Archive)
	case "install-module":
		result, err = prootruntime.InstallModule(ctx, options)
	case "module-status":
		result, err = prootruntime.ModuleStatus(ctx, options.ModuleDir)
	default:
		var root string
		if args[0] != "module-stop" {
			root, err = prootruntime.ModuleRoot(ctx, options.ModuleDir)
		}
		if err == nil {
			{
				var value prootruntime.Result
				if args[0] == "module-stop" {
					value, err = prootruntime.ModuleStop(ctx, options.ModuleDir)
				} else {
					value, err = prootruntime.SuperviseDeployment(ctx, root, os.Stderr)
				}
				if err != nil && value.State == "" {
					value.State = "failed"
				}
				if *jsonOutput {
					if json.NewEncoder(out).Encode(value) != nil {
						return 1
					}
				} else if err != nil {
					fmt.Fprintln(stderr, err)
				} else {
					fmt.Fprintln(out, value.State)
				}
				return prootExitCode(err)
			}
		}
	}
	if err != nil {
		if result.State == "" {
			result.State = "failed"
		}
		result.Error = err.Error()
	}
	if *jsonOutput {
		if json.NewEncoder(out).Encode(result) != nil {
			return 1
		}
	} else if err != nil {
		fmt.Fprintln(stderr, result.State+": "+err.Error())
	} else {
		fmt.Fprintf(out, "%s: version=%s; sha256=%s\n", result.State, result.Version, result.SHA256)
	}
	return prootExitCode(err)
}
