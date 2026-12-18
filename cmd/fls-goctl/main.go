package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"fls-go/internal/buildinfo"
	"fls-go/internal/manager"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, stderr io.Writer) int {
	if len(args) != 0 && args[0] == "__update-helper" {
		if len(args) != 2 {
			return 2
		}
		return manager.RunUpdateHelper(args[1])
	}
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(out, "fls-goctl version [--json]\nfls-goctl install|update --package-dir PATH | --archive PATH --checksums PATH | --repo OWNER/REPO [--version TAG] [--channel stable|prerelease] [--system] [--no-start] [--yes] [--dry-run] [--json]\nfls-goctl uninstall --yes [--system] [--dry-run] [--json]\nfls-goctl service install|uninstall|status|start|stop|restart [--json]\nfls-goctl database verify --data-dir PATH --checkpoint ID [--json]\nfls-goctl database recover --data-dir PATH --checkpoint ID --target-dir NEW_PATH --yes [--json]\nfls-goctl backup create --data-dir PATH --output ARCHIVE [--json]\nfls-goctl backup preview --archive ARCHIVE [--json]\nfls-goctl backup restore --archive ARCHIVE --target-dir NEW_PATH --yes [--json]")
		fmt.Fprintln(out, "fls-goctl update-status --operation ID [--user|--system] [--json]")
		fmt.Fprintln(out, "fls-goctl proot prepare --archive PATH --checksums PATH [--root PATH] [--json]\nfls-goctl proot install-runtime --source-dir PATH [--root PATH] [--json]\nfls-goctl proot upgrade-runtime --source-dir PATH [--root PATH] [--json]\nfls-goctl proot runtime-status|recover-runtime [--root PATH] [--json]\nfls-goctl proot restore-runtime --runtime-sha256 SHA256 [--root PATH] [--json]\nfls-goctl proot discard-runtime-previous --previous-sha256 SHA256 [--root PATH] [--json]\nfls-goctl proot supervise --program-dir PATH [--root PATH] [--runtime-dir PATH] [--listen 127.0.0.1:5700] [--json]\nfls-goctl proot status [--root PATH] [--json]\nfls-goctl proot stop --instance ID [--root PATH] [--json]")
		fmt.Fprintln(out, "fls-goctl proot select-deployment --program-dir PATH --runtime-sha256 SHA256 --expected-deployment-sha256 SHA256|none [--root PATH] [--listen 127.0.0.1:5700] [--json]\nfls-goctl proot deployment-status|supervise-deployment [--root PATH] [--json]\nfls-goctl proot restore-deployment --deployment-sha256 SHA256 [--root PATH] [--json]")
		fmt.Fprintln(out, "fls-goctl proot stop-current [--root PATH] [--json]")
		fmt.Fprintln(out, "fls-goctl proot pack-runtime --source-dir PATH --archive PATH --architecture aarch64|arm|amd64 [--json]\nfls-goctl proot unpack-runtime --archive PATH --destination PATH --architecture aarch64|arm|amd64 --archive-sha256 SHA256 [--json]")
		fmt.Fprintln(out, "fls-goctl proot pack-module --native-package-dir PATH --package-dir PATH --archive RUNTIME_TAR_GZ --archive-sha256 SHA256 --destination MODULE_ZIP [--json]\nfls-goctl proot inspect-module --archive MODULE_ZIP [--json]\nfls-goctl proot install-module --archive MODULE_ZIP --module-dir PATH --expected-deployment-sha256 SHA256|none|current [--root PATH] [--listen ADDRESS] [--json]\nfls-goctl proot module-status|module-supervise|module-stop --module-dir PATH [--json]")
		fmt.Fprintln(out, "fls-goctl proot install-deployment --source-dir PATH --package-dir PATH|--archive PATH --checksums PATH --expected-deployment-sha256 SHA256|none|current [--root PATH] [--listen 127.0.0.1:5700] [--json]")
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
	if args[0] == "database" {
		return databaseCommand(args[1:], out, stderr)
	}
	if args[0] == "backup" {
		return backupCommand(args[1:], out, stderr)
	}
	if args[0] == "update-status" {
		return updateStatusCommand(args[1:], out, stderr)
	}
	if args[0] == "proot" {
		return prootCommand(args[1:], out, stderr)
	}
	if args[0] == "install" || args[0] == "update" || args[0] == "uninstall" {
		jsonRequested := false
		for _, arg := range args[1:] {
			if arg == "--json" {
				jsonRequested = true
			}
		}
		options, err := manager.Parse(args[0], args[1:])
		if err != nil {
			failure := err.(*manager.Failure)
			return report(manager.Result{Action: args[0], State: failure.State, Platform: buildinfo.Current().Platform, Service: "none", Error: failure.Message}, failure.Code, options.JSON || jsonRequested, out, stderr)
		}
		var controller *manager.Manager
		if options.System {
			controller, err = manager.NewSystem()
		} else {
			controller, err = manager.New()
		}
		if err != nil {
			code, state := 3, "failed"
			if value, ok := err.(*manager.Failure); ok {
				code, state = value.Code, value.State
			}
			return report(manager.Result{Action: args[0], State: state, Platform: buildinfo.Current().Platform, Service: "none", Error: err.Error()}, code, options.JSON, out, stderr)
		}
		result, code := controller.Run(options)
		return report(result, code, options.JSON, out, stderr)
	}
	if args[0] == "service" {
		jsonOutput := false
		for _, arg := range args[1:] {
			if arg == "--json" {
				jsonOutput = true
			}
		}
		return runService(args[1:], jsonOutput, out, stderr)
	}
	fmt.Fprintln(stderr, "unknown command")
	return 2
}

func runService(args []string, jsonOutput bool, out, stderr io.Writer) int {
	result := manager.ServiceResult{Action: "service", State: "failed", Platform: buildinfo.Current().Platform}
	if len(args) == 0 {
		result.Error = "service action is required"
		return reportService(result, 2, jsonOutput, out, stderr)
	}
	action := args[0]
	seenJSON := false
	for _, arg := range args[1:] {
		if arg != "--json" || seenJSON {
			result.Error = "unexpected or duplicate service argument"
			return reportService(result, 2, jsonOutput, out, stderr)
		}
		seenJSON = true
	}
	result, code := manager.ControlService(action)
	return reportService(result, code, jsonOutput, out, stderr)
}

func reportService(result manager.ServiceResult, code int, jsonOutput bool, out, stderr io.Writer) int {
	if jsonOutput {
		if err := json.NewEncoder(out).Encode(result); err != nil {
			return 1
		}
	} else if code != 0 {
		fmt.Fprintln(stderr, result.State+": "+result.Error)
	} else {
		service := strings.TrimPrefix(result.Service, "systemd:")
		service = strings.TrimPrefix(service, "windows:")
		fmt.Fprintf(out, "service %s: %s; installed=%t; enabled=%t; name=%s\n", result.Action, result.State, result.Installed, result.Enabled, service)
	}
	return code
}

func report(result manager.Result, code int, jsonOutput bool, out, stderr io.Writer) int {
	if jsonOutput {
		if err := json.NewEncoder(out).Encode(result); err != nil {
			return 1
		}
	} else if code != 0 {
		fmt.Fprintln(stderr, result.State+": "+result.Error)
		if result.OperationID != "" {
			fmt.Fprintln(stderr, "operation="+result.OperationID+"; query update-status for the original result")
		}
	} else if result.State == "scheduled" {
		fmt.Fprintln(out, "update scheduled: operation="+result.OperationID+"; query update-status for completion")
	} else {
		fmt.Fprintln(out, result.Action+" "+result.State+": "+result.Version+"; program="+result.ProgramDir+"; retained data="+result.DataDir)
	}
	return code
}
