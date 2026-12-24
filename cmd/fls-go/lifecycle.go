package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"fls-go/internal/buildinfo"
	"fls-go/internal/manager"
)

func buildPlatform() string { return buildinfo.Current().Platform }

func runLifecycle(action string, args []string, out, stderr io.Writer) int {
	jsonRequested := false
	for _, arg := range args {
		if arg == "--json" {
			jsonRequested = true
		}
	}
	options, err := manager.Parse(action, args)
	if err != nil {
		failure := err.(*manager.Failure)
		return reportManagerResult(manager.Result{Action: action, State: failure.State, Platform: buildPlatform(), Error: failure.Message}, failure.Code, options.JSON || jsonRequested, out, stderr)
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
		return reportManagerResult(manager.Result{Action: action, State: state, Platform: buildPlatform(), Service: "none", Error: err.Error()}, code, options.JSON, out, stderr)
	}
	result, code := controller.Run(options)
	return reportManagerResult(result, code, options.JSON, out, stderr)
}

func runService(args []string, jsonOutput bool, out, stderr io.Writer) int {
	result := manager.ServiceResult{Action: "service", State: "failed", Platform: buildinfo.Current().Platform}
	if len(args) == 0 {
		result.Error = "service action is required"
		return reportServiceResult(result, 2, jsonOutput, out, stderr)
	}
	action := args[0]
	seenJSON := false
	for _, arg := range args[1:] {
		if arg != "--json" || seenJSON {
			result.Error = "unexpected or duplicate service argument"
			return reportServiceResult(result, 2, jsonOutput, out, stderr)
		}
		seenJSON = true
	}
	result, code := manager.ControlService(action)
	return reportServiceResult(result, code, jsonOutput, out, stderr)
}

func reportServiceResult(result manager.ServiceResult, code int, jsonOutput bool, out, stderr io.Writer) int {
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

func reportManagerResult(result manager.Result, code int, jsonOutput bool, out, stderr io.Writer) int {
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
