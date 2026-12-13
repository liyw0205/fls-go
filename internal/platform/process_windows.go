package platform

import (
	"errors"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processImpl struct {
	process   windows.Handle
	job       windows.Handle
	processID int
}

func startProcess(spec ProcessSpec) (_ *processImpl, startErr error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if startErr != nil {
			windows.CloseHandle(job)
		}
	}()
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, err
	}
	attributes, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer attributes.Delete()
	// PROC_THREAD_ATTRIBUTE_JOB_LIST binds the child atomically at creation,
	// before it can execute or spawn an unowned descendant (Windows 10+).
	const jobListAttribute = 0x0002000d
	if err = attributes.Update(jobListAttribute, unsafe.Pointer(&job), unsafe.Sizeof(job)); err != nil {
		return nil, err
	}
	stdin := spec.Input
	if stdin == nil {
		stdin, err = os.Open(os.DevNull)
		if err != nil {
			return nil, err
		}
		defer stdin.Close()
	}
	stderr := spec.ErrorOutput
	if stderr == nil {
		stderr = spec.Output
	}
	handles := make([]windows.Handle, 3)
	parent := windows.CurrentProcess()
	for i, file := range []*os.File{stdin, spec.Output, stderr} {
		if err = windows.DuplicateHandle(parent, windows.Handle(file.Fd()), parent, &handles[i], 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return nil, err
		}
		defer windows.CloseHandle(handles[i])
	}
	if err = attributes.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])); err != nil {
		return nil, err
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attributes.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	startup.Flags = windows.STARTF_USESTDHANDLES
	startup.StdInput, startup.StdOutput, startup.StdErr = handles[0], handles[1], handles[2]
	application, err := windows.UTF16PtrFromString(spec.Args[0])
	if err != nil {
		return nil, err
	}
	line := spec.WindowsCommandLine
	if line == "" {
		line = windows.ComposeCommandLine(spec.Args)
	}
	command, err := windows.UTF16FromString(line)
	if err != nil || len(command) > 32767 {
		return nil, ErrProcessSpec
	}
	directory, err := windows.UTF16PtrFromString(spec.WorkingDir)
	if err != nil {
		return nil, err
	}
	var environment []uint16
	var env *uint16
	if spec.Env != nil {
		entries := append([]string(nil), spec.Env...)
		sort.SliceStable(entries, func(i, j int) bool { return strings.ToUpper(entries[i]) < strings.ToUpper(entries[j]) })
		environment = utf16.Encode([]rune(strings.Join(entries, "\x00") + "\x00\x00"))
		env = &environment[0]
	}
	var info windows.ProcessInformation
	err = windows.CreateProcess(application, &command[0], nil, nil, true, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT|windows.CREATE_NEW_PROCESS_GROUP, env, directory, &startup.StartupInfo, &info)
	runtime.KeepAlive(environment)
	runtime.KeepAlive(handles)
	if err != nil {
		return nil, err
	}
	windows.CloseHandle(info.Thread)
	return &processImpl{process: info.Process, job: job, processID: int(info.ProcessId)}, nil
}

func (p *processImpl) pid() int { return p.processID }

func (p *processImpl) waitLeader() error {
	state, err := windows.WaitForSingleObject(p.process, windows.INFINITE)
	if err != nil {
		return err
	}
	if state != windows.WAIT_OBJECT_0 {
		return ErrProcessTree
	}
	return nil
}

func (p *processImpl) terminate() error { return windows.TerminateJobObject(p.job, 1) }

func (p *processImpl) interrupt() error {
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(p.processID)); err == nil {
		return nil
	} else if terminateErr := p.terminate(); terminateErr != nil {
		return errors.Join(err, terminateErr)
	}
	return nil
}

func (p *processImpl) drain(gracefulUntil time.Time) error {
	// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION uses only fixed-width fields.
	var accounting struct {
		TotalUserTime, TotalKernelTime, ThisPeriodTotalUserTime, ThisPeriodTotalKernelTime int64
		TotalPageFaultCount, TotalProcesses, ActiveProcesses, TotalTerminatedProcesses     uint32
	}
	for time.Now().Before(gracefulUntil) {
		err := windows.QueryInformationJobObject(p.job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil)
		if err != nil {
			return err
		}
		if accounting.ActiveProcesses == 0 {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	err := windows.QueryInformationJobObject(p.job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil)
	if err != nil {
		return err
	}
	if accounting.ActiveProcesses > 0 {
		if err := p.terminate(); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := windows.QueryInformationJobObject(p.job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil)
		if err != nil {
			return err
		}
		if accounting.ActiveProcesses == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return ErrProcessTree
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (p *processImpl) release() (ProcessExit, error) {
	var value uint32
	if err := windows.GetExitCodeProcess(p.process, &value); err != nil {
		return ProcessExit{}, err
	}
	code := int(value)
	err := errors.Join(windows.CloseHandle(p.process), windows.CloseHandle(p.job))
	return ProcessExit{ReturnCode: &code, TreeReleased: true}, err
}
