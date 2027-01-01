//go:build !linux && !android

package chrootenv

import (
	"context"
	"database/sql"
	"errors"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

var errUnsupported = errors.New("chroot 运行环境仅支持 Linux/Android 主机")

// Manager keeps the same surface on unsupported platforms; New always returns
// nil so the panel behaves exactly like before on those hosts.
type Manager struct{}

func New() *Manager { return nil }

func (m *Manager) Configured() bool                  { return false }
func (m *Manager) Active() bool                      { return false }
func (m *Manager) Invalidate()                       {}
func (m *Manager) Status() Status                    { return Status{State: StateAbsent} }
func (m *Manager) LookPathIn(string) (string, error) { return "", errUnsupported }
func (m *Manager) WrapCommand(string, ...string) ([]string, error) {
	return nil, errUnsupported
}
func (m *Manager) WrapCommandEnv(string, []string, ...string) ([]string, error) {
	return nil, errUnsupported
}
func (m *Manager) Run(context.Context, string, ...string) ([]byte, error) { return nil, errUnsupported }
func (m *Manager) EnsureMounts() []string                                 { return nil }
func (m *Manager) RecordRuntime(string) error                             { return errUnsupported }
func (m *Manager) RecordedRuntimes() []string                             { return nil }
func (m *Manager) Prepare(context.Context, string, func(string)) error    { return errUnsupported }
func (m *Manager) InstallRuntime(context.Context, string, func(string)) error {
	return errUnsupported
}
func (m *Manager) SubmitPrepare(context.Context, *jobs.Service, operations.Request, string) (jobs.Submission, error) {
	return jobs.Submission{}, errUnsupported
}
func (m *Manager) PrepareHandler(context.Context, jobs.Job, jobs.Progress) (operations.Change, error) {
	return operations.Change{}, errUnsupported
}
func (m *Manager) Reconcile(context.Context, *sql.Tx, jobs.Job, string) (operations.Change, error) {
	return operations.Change{}, errUnsupported
}
