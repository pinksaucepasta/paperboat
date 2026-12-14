//go:build windows

package elevation

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// RerunElevated runs executable with args through a UAC prompt ("runas"), waits for it and returns its exit code.
// It is the CLI's one escalation (adminclient): the same pb command again, with an administrator token, in its
// own console window so any question it asks can be answered. An already elevated caller never gets here: the
// service only asks for an administrator when the caller is not one.
//
// The elevated child never outlives this process: it is ended when ctx ends (Ctrl-C, the caller's bound) and, through
// a kill-on-close job, when this process dies. Its own children may leave the job (uninstall's detached helper must
// outlive it).
func RerunElevated(ctx context.Context, executable string, args []string) (int, error) {
	validated, pin, err := pinExecutable(executable)
	if err != nil {
		return -1, errors.Join(ErrElevationUnavailable, err)
	}
	quoted := make([]string, len(args))
	for index, argument := range args {
		quoted[index] = quoteWindowsArgument(argument)
	}
	process, err := rerunLaunch(validated, strings.Join(quoted, " "), filepath.Dir(validated))
	// The pin only keeps the file from changing between its check and the launch. Held longer, it denies the elevated
	// child renaming its own image aside (uninstall from the installed pb.exe).
	_ = windows.CloseHandle(pin)
	if err != nil {
		return -1, classifyLaunchError(err)
	}
	defer windows.CloseHandle(process)
	// shortcut: a handle without job rights leaves only the ctx path (Ctrl-C, the bound) to end the child; whether
	// AppInfo's handle to a UAC child carries PROCESS_SET_QUOTA is not proven on a real prompt. Make it fatal once it is.
	if job, err := rerunJob(process); err == nil {
		defer windows.CloseHandle(job)
	}
	if err := waitForProcessExit(ctx, process); err != nil {
		_ = stopProcessAndWait(process)
		return -1, err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(process, &code); err != nil {
		return -1, err
	}
	return int(code), nil
}

// rerunLaunch starts the elevated child (a test seam).
var rerunLaunch = shellExecuteShown

// rerunJob puts process in a new job that kills it when the job's last handle closes (this process ends); processes
// it starts break away silently.
func rerunJob(process windows.Handle) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return 0, errors.Join(err, windows.CloseHandle(job))
	}
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		return 0, errors.Join(err, windows.CloseHandle(job))
	}
	return job, nil
}

func shellExecuteShown(executable, parameters, directory string) (windows.Handle, error) {
	verb, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return 0, err
	}
	file, err := windows.UTF16PtrFromString(executable)
	if err != nil {
		return 0, err
	}
	args, err := windows.UTF16PtrFromString(parameters)
	if err != nil {
		return 0, err
	}
	workingDirectory, err := windows.UTF16PtrFromString(directory)
	if err != nil {
		return 0, err
	}
	info := shellExecuteInfo{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfo{})),
		fMask:        seeMaskNoCloseProcess | seeMaskNoAsync,
		lpVerb:       verb,
		lpFile:       file,
		lpParameters: args,
		lpDirectory:  workingDirectory,
		nShow:        windows.SW_SHOWNORMAL,
	}
	result, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info)))
	runtime.KeepAlive(verb)
	runtime.KeepAlive(file)
	runtime.KeepAlive(args)
	runtime.KeepAlive(workingDirectory)
	if result == 0 {
		if callErr == nil || errors.Is(callErr, windows.ERROR_SUCCESS) {
			callErr = windows.GetLastError()
		}
		if callErr == nil {
			callErr = errors.New("ShellExecuteExW failed")
		}
		return 0, callErr
	}
	if info.hProcess == 0 {
		return 0, errors.New("ShellExecuteExW returned no process handle")
	}
	return info.hProcess, nil
}
