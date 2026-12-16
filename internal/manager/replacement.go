package manager

import (
	"errors"
	"path/filepath"
	"reflect"
)

type replacementPlan struct {
	Format       int
	OperationID  string
	ParentPID    uint32
	Installation Installation
	Options      Options
}

func (m *Manager) performReplacement(plan replacementPlan, waitParent func() error) (Result, int) {
	result := Result{Action: "update", State: "failed", Platform: m.Host, RetainedData: true,
		OperationID: plan.OperationID, ProgramDir: filepath.Join(m.Paths.Root, "current"), DataDir: m.Paths.Data, Service: "none"}
	finish := func(err error) (Result, int) {
		value := failure(err)
		result.State, result.Error, result.ExitCode = value.State, value.Message, value.Code
		return result, value.Code
	}
	if plan.Format != 1 || !updateOperationPattern.MatchString(plan.OperationID) || plan.ParentPID == 0 ||
		plan.Options.Action != "update" || plan.Options.DryRun || !plan.Options.Yes || !plan.Options.NoStart ||
		plan.Options.Repo != "" || plan.Options.Archive != "" || plan.Options.Checksums != "" ||
		plan.Options.PackageDir == "" || plan.Options.DataDir != "" || plan.Options.Version != "" || plan.Options.Channel != "" ||
		plan.Options.System != plan.Installation.System || !samePath(plan.Installation.Root, m.Paths.Root) ||
		!samePath(plan.Installation.Data, m.Paths.Data) || !samePath(plan.Installation.Bin, m.Paths.Bin) || plan.Installation.Host != m.Host || plan.Installation.Current == nil {
		return finish(errors.New("invalid update helper plan"))
	}
	state, err := readInstallation(m.Paths.Root, m.Host, m.Paths.Bin)
	if err != nil || !reflect.DeepEqual(state, &plan.Installation) {
		return finish(errors.New("installation changed after the update helper was scheduled"))
	}
	if err := checkDataOwner(m.Paths, state); err != nil {
		return finish(err)
	}
	if err := waitParent(); err != nil {
		return finish(fail(6, "unknown", "update helper could not confirm parent exit: "+err.Error()))
	}
	// The installation binding is checked again under the transaction lock.
	m.expectedInstallation = &plan.Installation
	result, code := m.Run(plan.Options)
	result.OperationID, result.ExitCode = plan.OperationID, code
	result.ProgramDir, result.DataDir = filepath.Join(m.Paths.Root, "current"), m.Paths.Data
	return result, code
}
