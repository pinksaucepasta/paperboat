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
func RerunElevated(ctx context.Context, executable string, args []string) (int, error) {
	validated, handle, err := pinExecutable(executable)
	if err != nil {
		return -1, errors.Join(ErrElevationUnavailable, err)
	}
	defer windows.CloseHandle(handle)
	quoted := make([]string, len(args))
	for index, argument := range args {
		quoted[index] = quoteWindowsArgument(argument)
	}
	process, err := shellExecuteShown(validated, strings.Join(quoted, " "), filepath.Dir(validated))
	if err != nil {
		return -1, classifyLaunchError(err)
	}
	defer windows.CloseHandle(process)
	if err := waitForProcessExit(ctx, process); err != nil {
		return -1, err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(process, &code); err != nil {
		return -1, err
	}
	return int(code), nil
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
