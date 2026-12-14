//go:build windows

package service

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/shared/safego"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

var ErrWindowsServiceEntry = errors.New("invalid Windows Paperboat service entry")
var ErrEnrolledOwnerMissing = errors.New("enrolled Windows owner account no longer exists")

// ErrWindowsServiceHandoff indicates that a service has started its successor
// and is exiting intentionally before SCM readiness. It is not a startup
// failure and must not be reported as one by the SCM entry wrapper.
var ErrWindowsServiceHandoff = errors.New("Windows Paperboat service handed off")

// ServiceEntryConfig is the fixed, generated service command. A service entry
// never accepts a caller-provided command line. The updater runs directly as
// LocalSystem; hostd uses the enrolled SID to obtain an interactive user token
// before starting the workload owner.
type ServiceEntryConfig struct {
	Name        string
	Executable  string
	Arguments   []string
	EnrolledSID string
	Environment map[string]string
	// LogPath receives the workload's stdout and stderr (append-only, protected, bounded); empty discards them.
	LogPath string
	// LaunchFailure receives a startup error before SCM transitions to stopped.
	// Production callers use this for bounded service diagnostics; native
	// qualification uses it to preserve exact S4U failure evidence.
	LaunchFailure func(error)
	// StartPrivilegedSidecar starts fixed LocalSystem-only infrastructure owned
	// by the SCM parent. The returned function must stop it synchronously.
	StartPrivilegedSidecar func(context.Context) (PrivilegedSidecar, error)
	// StopInputEnv, when set, makes the workload's stdin a pipe the service closes on an SCM stop, and sets this
	// variable to "1" in its environment: the workload then shuts down itself (the SIGTERM a Unix service manager
	// sends) and is terminated only after workloadStopGrace. Without it an SCM stop terminates the workload at once.
	StopInputEnv string
}

// workloadStopGrace bounds a workload's own shutdown after the service closed its stop input: hostd's worker
// sends its offline goodbye within its 5 s stop grace (hostruntimecmd windowsWorkerStopGrace), then hostd exits.
const workloadStopGrace = 20 * time.Second

type PrivilegedSidecar struct{ Done <-chan error }

// RunWindowsSystemServiceWithReady is the SCM entry point for a long-lived
// LocalSystem service whose process owns an application control endpoint. The
// callback must be invoked only after that endpoint accepts connections. SCM
// remains in StartPending until the callback succeeds, so service lifecycle
// installation cannot report success while the updater is still initializing.
func RunWindowsSystemServiceWithReady(name string, run func(context.Context, func() error) error) error {
	if name == "" || len(name) > 256 || run == nil {
		return ErrWindowsServiceEntry
	}
	return svc.Run(name, &systemServiceEntry{run: run, waitReady: true})
}

type systemServiceEntry struct {
	run       func(context.Context, func() error) error
	waitReady bool
}

func (s *systemServiceEntry) Execute(_ []string, requests <-chan svc.ChangeRequest, statuses chan<- svc.Status) (bool, uint32) {
	statuses <- svc.Status{State: svc.StartPending, WaitHint: 90_000, CheckPoint: 1}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	readyCh := make(chan struct{}, 1)
	var readyOnce sync.Once
	ready := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.waitReady {
			readyOnce.Do(func() { readyCh <- struct{}{} })
		}
		return nil
	}
	done := make(chan error, 1)
	go func() {
		defer safego.Report()
		if s.waitReady {
			done <- s.run(ctx, ready)
			return
		}
		done <- s.run(ctx, nil)
	}()
	accepts := svc.AcceptStop | svc.AcceptShutdown
	if s.waitReady {
		select {
		case <-readyCh:
		case err := <-done:
			if onlyServiceError(err, ErrWindowsServiceHandoff) {
				return false, 0
			}
			return true, 1
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				statuses <- request.CurrentStatus
			case svc.Stop, svc.Shutdown:
				return stopSystemWorkload(cancel, done, requests, statuses, accepts, func(err error) bool {
					return onlyContextCanceled(err) || onlyServiceError(err, ErrWindowsServiceHandoff)
				})
			}
		}
	}
	statuses <- svc.Status{State: svc.Running, Accepts: accepts}
	for {
		select {
		case err := <-done:
			if err != nil {
				return true, 1
			}
			return false, 0
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				statuses <- request.CurrentStatus
			case svc.Stop, svc.Shutdown:
				return stopSystemWorkload(cancel, done, requests, statuses, accepts, onlyContextCanceled)
			}
		}
	}
}

// systemServiceStopLimit bounds a system service's stop; a variable for tests.
var systemServiceStopLimit = 30 * time.Second

// stopSystemWorkload cancels the workload and waits for it to return, at most systemServiceStopLimit: a workload that
// does not stop, or a second Stop, ends the service anyway instead of leaving SCM in StopPending. That exit is clean:
// a stop was asked for, and an error exit would make SCM's recovery start the service again (failure actions run on
// non-crash failures) under the uninstall or binary replacement that stopped it.
// Prior art: teleport lib/windowsservice/run_windows.go (30 s terminate timeout), cloudflared
// cmd/cloudflared/windows_service.go (a second stop returns at once).
func stopSystemWorkload(cancel context.CancelFunc, done <-chan error, requests <-chan svc.ChangeRequest, statuses chan<- svc.Status,
	accepts svc.Accepted, clean func(error) bool) (bool, uint32) {
	statuses <- svc.Status{State: svc.StopPending, Accepts: accepts, WaitHint: uint32(systemServiceStopLimit.Milliseconds())}
	cancel()
	limit := time.NewTimer(systemServiceStopLimit)
	defer limit.Stop()
	for {
		select {
		case err := <-done:
			if err != nil && !clean(err) {
				return true, 1
			}
			return false, 0
		case <-limit.C:
			return false, 0
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				statuses <- request.CurrentStatus
			case svc.Stop, svc.Shutdown:
				return false, 0
			}
		}
	}
}

type serviceEntry struct{ config ServiceEntryConfig }

func onlyContextCanceled(err error) bool {
	return onlyServiceError(err, context.Canceled)
}

func onlyServiceError(err, expected error) (matched bool) {
	defer func() {
		if recover() != nil {
			matched = false
		}
	}()
	return onlyServiceErrorDepth(err, expected, 0)
}

func onlyServiceErrorDepth(err, expected error, depth int) bool {
	if err == nil {
		return false
	}
	if depth >= 16 {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !onlyServiceErrorDepth(child, expected, depth+1) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return onlyServiceErrorDepth(wrapped.Unwrap(), expected, depth+1)
	}
	return err == expected
}

type workloadExit struct {
	code uint32
	err  error
}

// workloadRestartFloor keeps a workload that asks for a restart at once after every launch from looping here:
// such an exit is left to the SCM's recovery delay as a failure.
const workloadRestartFloor = 5 * time.Second

type enrolledProcess struct {
	process windows.Handle
	job     windows.Handle
	// stopInput is the write end of the workload's stdin when the service asked for a stop input (StopInputEnv).
	stopInput               windows.Handle
	jobTerminationRequested bool
	sessionID               uint32
	profile                 *loadedOwnerProfile
}

func (p *enrolledProcess) Close() error {
	p.requestStop()
	if err := p.closeJob(); err != nil {
		return err
	}
	if p.process != 0 {
		waitResult, waitErr := windows.WaitForSingleObject(p.process, 15_000)
		if waitErr != nil {
			return waitErr
		}
		if waitResult != windows.WAIT_OBJECT_0 {
			return windows.ERROR_TIMEOUT
		}
		if err := windows.Close(p.process); err != nil {
			return err
		}
		p.process = 0
	}
	if p.job != 0 {
		if err := waitWindowsJobEmpty(p.job, 15*time.Second); err != nil {
			return err
		}
		if err := windows.Close(p.job); err != nil {
			return err
		}
		p.job = 0
	}
	if p.profile != nil {
		if err := p.profile.Close(); err != nil {
			return err
		}
		p.profile = nil
	}
	return nil
}

type windowsJobBasicAccountingInformation struct {
	PerProcessUserTime       int64
	PerJobUserTime           int64
	ThisPeriodUserTime       int64
	ThisPeriodKernelTime     int64
	TotalPageFaultCount      uint32
	TotalProcesses           uint32
	ActiveProcesses          uint32
	TotalTerminatedProcesses uint32
}

var _ [48 - unsafe.Sizeof(windowsJobBasicAccountingInformation{})]byte
var _ [unsafe.Sizeof(windowsJobBasicAccountingInformation{}) - 48]byte
var _ [40 - unsafe.Offsetof(windowsJobBasicAccountingInformation{}.ActiveProcesses)]byte
var _ [unsafe.Offsetof(windowsJobBasicAccountingInformation{}.ActiveProcesses) - 40]byte

func waitWindowsJobEmpty(job windows.Handle, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var accounting windowsJobBasicAccountingInformation
		var returned uint32
		if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), &returned); err != nil {
			return err
		}
		if returned < uint32(unsafe.Sizeof(accounting)) {
			return windows.ERROR_INVALID_DATA
		}
		if accounting.ActiveProcesses == 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return windows.ERROR_TIMEOUT
		}
		//paperboat:allow-source-policy sleep owner=windows-service reason=bounded-job-accounting-quiescence-poll
		time.Sleep(20 * time.Millisecond)
	}
}

func enrolledProcessStartupInfo() windows.StartupInfo {
	return windows.StartupInfo{
		Cb:         uint32(unsafe.Sizeof(windows.StartupInfo{})),
		Flags:      windows.STARTF_USESHOWWINDOW,
		ShowWindow: windows.SW_HIDE,
	}
}

func cleanFailedEnrolledLaunch(info windows.ProcessInformation, job windows.Handle) error {
	var result error
	if info.Thread != 0 {
		result = errors.Join(result, windows.Close(info.Thread))
	}
	if job != 0 {
		result = errors.Join(result, windows.TerminateJobObject(job, 1))
	}
	if info.Process != 0 {
		result = errors.Join(result, windows.TerminateProcess(info.Process, 1))
		waitResult, waitErr := windows.WaitForSingleObject(info.Process, 15_000)
		if waitErr != nil {
			result = errors.Join(result, waitErr)
		} else if waitResult != windows.WAIT_OBJECT_0 {
			result = errors.Join(result, windows.ERROR_TIMEOUT)
		} else {
			result = errors.Join(result, windows.Close(info.Process))
		}
	}
	if job != 0 {
		if err := waitWindowsJobEmpty(job, 15*time.Second); err != nil {
			result = errors.Join(result, err)
		} else {
			result = errors.Join(result, windows.Close(job))
		}
	}
	return result
}

func enrolledSessionToken(enrolledSID string) (windows.Token, uint32, *loadedOwnerProfile, error) {
	var sessions *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count); err != nil {
		return s4uOwnerToken(enrolledSID)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	if count == 0 || sessions == nil {
		return s4uOwnerToken(enrolledSID)
	}
	var closeErr error
	candidates := append([]windows.WTS_SESSION_INFO(nil), unsafe.Slice(sessions, int(count))...)
	sort.Slice(candidates, func(i, j int) bool {
		left, right := sessionPriority(candidates[i].State), sessionPriority(candidates[j].State)
		if left != right {
			return left < right
		}
		return candidates[i].SessionID < candidates[j].SessionID
	})
	for _, candidate := range candidates {
		if sessionPriority(candidate.State) > 2 {
			continue
		}
		var token windows.Token
		if err := windows.WTSQueryUserToken(candidate.SessionID, &token); err != nil {
			continue
		}
		user, err := token.GetTokenUser()
		if err == nil && user != nil && user.User.Sid != nil && user.User.Sid.String() == enrolledSID {
			return token, candidate.SessionID, nil, nil
		}
		closeErr = errors.Join(closeErr, token.Close())
	}
	resultToken, resultSession, resultProfile, resultErr := s4uOwnerToken(enrolledSID)
	return resultToken, resultSession, resultProfile, errors.Join(closeErr, resultErr)
}

func sessionPriority(state uint32) int {
	switch state {
	case windows.WTSActive:
		return 0
	case windows.WTSConnected:
		return 1
	case windows.WTSDisconnected:
		return 2
	default:
		return 3
	}
}

func killOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return 0, errors.Join(err, windows.Close(job))
	}
	return job, nil
}

func serviceEntryEnvironmentKey(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if !(character == '_' || character >= 'A' && character <= 'Z' || character >= 'a' && character <= 'z' || character >= '0' && character <= '9') {
			return false
		}
	}
	return true
}

func validServiceSID(value string) bool {
	sid, err := windows.StringToSid(value)
	return err == nil && sid != nil && sid.String() == value
}

func (p *enrolledProcess) closeJob() error {
	if p.job == 0 || p.jobTerminationRequested {
		return nil
	}
	if err := windows.TerminateJobObject(p.job, 1); err != nil {
		return err
	}
	p.jobTerminationRequested = true
	return nil
}

// requestStop closes the workload's stop input; it reports whether there was one to close.
func (p *enrolledProcess) requestStop() bool {
	if p.stopInput == 0 {
		return false
	}
	_ = windows.CloseHandle(p.stopInput)
	p.stopInput = 0
	return true
}
