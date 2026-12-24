package main

import (
	"flag"
	"io"

	"fls-go/internal/buildinfo"
	"fls-go/internal/manager"
)

func updateStatusCommand(args []string, out, stderr io.Writer) int {
	flags := flag.NewFlagSet("update-status", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	operation := flags.String("operation", "", "original update operation ID")
	system := flags.Bool("system", false, "system installation")
	user := flags.Bool("user", false, "user installation")
	jsonOutput := flags.Bool("json", false, "JSON result")
	jsonRequested := false
	for _, arg := range args {
		jsonRequested = jsonRequested || arg == "--json"
	}
	err := flags.Parse(args)
	result := manager.Result{Action: "update", State: "failed", Platform: buildinfo.Current().Platform, Service: "none", RetainedData: true}
	if err != nil || flags.NArg() != 0 || *operation == "" || *system && *user {
		result.Error = "provide --operation ID and optionally --system or --user"
		return reportManagerResult(result, 2, *jsonOutput || jsonRequested, out, stderr)
	}
	var controller *manager.Manager
	if *system {
		controller, err = manager.NewSystem()
	} else {
		controller, err = manager.New()
	}
	if err != nil {
		result.Error = err.Error()
		return reportManagerResult(result, 3, *jsonOutput, out, stderr)
	}
	result, code := controller.UpdateStatus(*operation)
	return reportManagerResult(result, code, *jsonOutput, out, stderr)
}
