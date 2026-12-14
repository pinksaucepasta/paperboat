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
// When ctx ends (Ctrl-C, the caller's bound), even with the prompt still open, it returns at once. This medium-
// integrity process cannot end or job the high-integrity child (AppInfo hands back a limited handle): the child
// watches this process instead and stops when it exits (WatchElevatingParent).
func RerunElevated(ctx context.Context, executable string, args []string) (int, error) {
	validated, pin, err := pinExecutable(executable)
	if err != nil {
		return -1, errors.Join(ErrElevationUnavailable, err)
	}
	quoted := make([]string, len(args))
	for index, argument := range args {
		quoted[index] = quoteWindowsArgument(argument)
	}
	launched, launch := make(chan launchResult, 1), rerunLaunch // read once: the goroutine may outlive this call
	go func() {
		process, err := launch(validated, strings.Join(quoted, " "), filepath.Dir(validated))
		// The pin only keeps the file from changing between its check and the launch. Held longer, it denies the
		// elevated child renaming its own image aside (uninstall from the installed pb.exe).
		_ = windows.CloseHandle(pin)
		launched <- launchResult{handle: process, err: err}
	}()
	var result launchResult
	select {
	case result = <-launched:
	case <-ctx.Done():
		go func() {
			if late := <-launched; late.handle != 0 {
				_ = windows.CloseHandle(late.handle) // the child stops by itself once this process exits
			}
		}()
		return -1, ctx.Err()
	}
	if result.err != nil {
		return -1, classifyLaunchError(result.err)
	}
	defer windows.CloseHandle(result.handle)
	if err := waitForProcessExit(ctx, result.handle); err != nil {
		return -1, err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(result.handle, &code); err != nil {
		return -1, err
	}
	return int(code), nil
}

// rerunLaunch starts the elevated child (a test seam).
var rerunLaunch = shellExecuteShown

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
