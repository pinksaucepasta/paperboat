//go:build windows

package hostinstall

// The Windows installation of the one-service design (CONTRACT P6): exactly two services, Paperboat (paperboatd,
// LocalSystem) and PaperboatSshd (unchanged role), the binary in Program Files\Paperboat\bin, and the state under
// ProgramData\Paperboat (statedir). No generations, pinned copies, activator, updater or per-role services.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	// WindowsServiceName is paperboatd's service.
	WindowsServiceName        = "Paperboat"
	windowsServiceDisplayName = "Paperboat"
	windowsServiceDescription = "Connects this computer to Paperboat."
	// windowsServiceSDDL: SYSTEM and Administrators full control; interactive users may query the service and start
	// it (pb service start when it stopped), nothing else (no stop, no reconfigure, no delete).
	windowsServiceSDDL  = "D:(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;SY)(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;BA)(A;;CCLCSWLORPRC;;;IU)"
	windowsReadyTimeout = 2 * time.Minute
)

// WindowsBinaryPath is the installed pb.exe: Program Files\Paperboat\bin\pb.exe (administrators-only writable).
func WindowsBinaryPath() string {
	root := os.Getenv("ProgramFiles")
	if root == "" || !filepath.IsAbs(root) {
		root = `C:\Program Files`
	}
	return filepath.Join(root, "Paperboat", "bin", "pb.exe")
}

// windowsServiceCommandLine is the service's ImagePath: always quoted, so a space in the path can never be read as a
// different program ("C:\Program.exe").
func windowsServiceCommandLine(executable string) string {
	return `"` + executable + `" daemon`
}

// windowsServiceConfig is the Paperboat service's configuration.
func windowsServiceConfig(executable string) mgr.Config {
	return mgr.Config{
		ServiceType:      windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:        mgr.StartAutomatic,
		ErrorControl:     mgr.ErrorNormal,
		BinaryPathName:   windowsServiceCommandLine(executable),
		ServiceStartName: "LocalSystem",
		DisplayName:      windowsServiceDisplayName,
		Description:      windowsServiceDescription,
	}
}

// windowsServiceRecovery restarts paperboatd after every failure; paperboatd exits non-zero to restart itself after
// an update (rootupdate), so non-crash failures count too.
func windowsServiceRecovery() []mgr.RecoveryAction {
	return []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: time.Second},
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	}
}

// InstallRequest is what the elevated installer knows: the invoking (login) user and the control URL.
type InstallRequest struct {
	User       string // DOMAIN\name or name, as Windows reports the elevating user
	UserSID    string
	Home       string
	ControlURL string
	// Source is the pb.exe to install (the running binary when empty).
	Source string
}

func validateInstallRequest(request InstallRequest) error {
	sid, err := windows.StringToSid(request.UserSID)
	if err != nil || sid == nil || !sid.IsValid() || sid.String() != request.UserSID {
		return fmt.Errorf("%w: the login user's SID is invalid", ErrInvalidRequest)
	}
	if request.User == "" || len(request.User) > 256 || strings.ContainsAny(request.User, "\x00\r\n") {
		return fmt.Errorf("%w: the login user's name is invalid", ErrInvalidRequest)
	}
	if request.Home != "" && (!filepath.IsAbs(request.Home) || strings.ContainsAny(request.Home, "\x00\r\n")) {
		return fmt.Errorf("%w: the login user's home is invalid", ErrInvalidRequest)
	}
	if !strings.HasPrefix(request.ControlURL, "https://") && !strings.HasPrefix(request.ControlURL, "http://") || strings.ContainsAny(request.ControlURL, "\x00\r\n ") {
		return fmt.Errorf("%w: the control URL is invalid", ErrInvalidRequest)
	}
	return nil
}

// installRecord is root\install.json for request.
func installRecord(request InstallRequest, now time.Time) statedir.Install {
	return statedir.Install{
		LoginUser: request.User, UID: -1, GID: -1, SID: request.UserSID, Home: request.Home,
		ControlURL: request.ControlURL, Version: buildinfo.Version, Installed: now.UTC(),
	}
}

// InstallService installs Paperboat on this computer (elevated): binary, install record, state directories, the
// Paperboat and PaperboatSshd services; then starts Paperboat and waits until its host child is ready.
func InstallService(ctx context.Context, request InstallRequest) error {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	if err := validateInstallRequest(request); err != nil {
		return err
	}
	source := request.Source
	if source == "" {
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		source = executable
	}
	manager, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("opening the Windows service manager: %w", err)
	}
	defer manager.Disconnect()
	// Replacing the binary of a running service: stop it first (an install over an install).
	if err := stopWindowsServiceIfRunning(ctx, manager, WindowsServiceName); err != nil {
		return err
	}
	if err := installWindowsBinary(source, WindowsBinaryPath()); err != nil {
		return fmt.Errorf("installing pb.exe: %w", err)
	}
	record := installRecord(request, time.Now())
	if err := statedir.WriteInstall(record); err != nil {
		return fmt.Errorf("writing the install record: %w", err)
	}
	if err := PrepareWindowsStateDirs(record); err != nil {
		return fmt.Errorf("preparing the Paperboat state directories: %w", err)
	}
	if err := registerWindowsService(manager, WindowsBinaryPath()); err != nil {
		return err
	}
	if err := setupWindowsSSHD(ctx, request.UserSID); err != nil {
		return err
	}
	if err := startWindowsService(ctx, manager, WindowsServiceName); err != nil {
		return err
	}
	return waitWindowsHostReady(ctx, windowsReadyTimeout)
}

func installWindowsBinary(source, target string) error {
	if strings.EqualFold(filepath.Clean(source), filepath.Clean(target)) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	staged := target + ".new"
	_ = os.Remove(staged)
	out, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		return errors.Join(err, out.Close(), os.Remove(staged))
	}
	if err := out.Sync(); err != nil {
		return errors.Join(err, out.Close(), os.Remove(staged))
	}
	if err := out.Close(); err != nil {
		return errors.Join(err, os.Remove(staged))
	}
	return windows.MoveFileEx(windows.StringToUTF16Ptr(staged), windows.StringToUTF16Ptr(target), windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func registerWindowsService(manager *mgr.Mgr, executable string) error {
	config := windowsServiceConfig(executable)
	service, err := manager.OpenService(WindowsServiceName)
	if err != nil {
		service, err = manager.CreateService(WindowsServiceName, executable, config, "daemon")
		if err != nil {
			return fmt.Errorf("registering the Paperboat service: %w", err)
		}
	}
	defer service.Close()
	// CreateService quotes only paths with spaces; set the exact, always-quoted command line.
	if err := service.UpdateConfig(config); err != nil {
		return fmt.Errorf("configuring the Paperboat service: %w", err)
	}
	if err := service.SetRecoveryActions(windowsServiceRecovery(), uint32((24 * time.Hour).Seconds())); err != nil {
		return fmt.Errorf("setting the Paperboat service's recovery: %w", err)
	}
	if err := service.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("setting the Paperboat service's recovery: %w", err)
	}
	return setWindowsServiceDACL(service.Handle, windowsServiceSDDL)
}

func setWindowsServiceDACL(handle windows.Handle, sddl string) error {
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetSecurityInfo(handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("protecting the Paperboat service: %w", err)
	}
	return nil
}

func windowsSSHDConfig(userSID string) windowsopenssh.Config {
	config := windowsopenssh.DefaultConfig(nil)
	config.OwnerSID = userSID
	config.ServiceExecutable = WindowsBinaryPath()
	config.ServiceSID = windowsopenssh.ServiceSID(config.ServiceName)
	config.StateRoot = filepath.Join(statedir.Base(), "ssh")
	return config
}

func setupWindowsSSHD(ctx context.Context, userSID string) error {
	if _, err := windowsopenssh.Setup(ctx, windowsSSHDConfig(userSID)); err != nil {
		return fmt.Errorf("setting up PaperboatSshd: %w", err)
	}
	return nil
}

func startWindowsService(ctx context.Context, manager *mgr.Mgr, name string) error {
	service, err := manager.OpenService(name)
	if err != nil {
		return err
	}
	defer service.Close()
	status, err := service.Query()
	if err != nil {
		return err
	}
	if status.State == svc.Running || status.State == svc.StartPending {
		return nil
	}
	if err := service.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("starting the %s service: %w", name, err)
	}
	return nil
}

func stopWindowsServiceIfRunning(ctx context.Context, manager *mgr.Mgr, name string) error {
	service, err := manager.OpenService(name)
	if err != nil {
		return nil // not installed
	}
	defer service.Close()
	status, err := service.Query()
	if err != nil || status.State == svc.Stopped {
		return err
	}
	if status.State != svc.StopPending {
		if _, err := service.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return fmt.Errorf("stopping the %s service: %w", name, err)
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		status, err = service.Query()
		if err != nil {
			return err
		}
		if status.State == svc.Stopped {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("the %s service did not stop", name)
}

// waitWindowsHostReady asks paperboatd for its status until the host child answers.
func waitWindowsHostReady(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := "the Paperboat service did not answer"
	for {
		response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpStatus})
		if err == nil && response.OK {
			var status adminapi.Status
			if decodeErr := json.Unmarshal(response.Result, &status); decodeErr == nil {
				if status.HostReady {
					return nil
				}
				last = "Paperboat started but is not connected yet"
			}
		} else if err != nil {
			last = err.Error()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for Paperboat to start: %s", last)
		case <-time.After(time.Second):
		}
	}
}

// Uninstall removes Paperboat from this computer. The elevated CLI runs it after adminapi uninstall stopped both
// children (amendment D15), and also when paperboatd is already down. It removes only fixed, owned paths: the two
// services, the processes started from the installed pb.exe (sessions owners outlive the service, C14),
// ProgramData\Paperboat and the binary directory. A file Windows keeps open (the running pb.exe) is renamed aside and
// deleted at the next restart.
func Uninstall(ctx context.Context) error {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	install, _ := statedir.ReadInstall()
	var result error
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	result = errors.Join(result, stopWindowsServiceIfRunning(ctx, manager, WindowsServiceName))
	result = errors.Join(result, terminateInstalledProcesses(WindowsBinaryPath()))
	config := windowsSSHDConfig(install.SID)
	result = errors.Join(result, windowsopenssh.RemoveServiceOwned(ctx, config), windowsopenssh.RemovePaperboatState(ctx, config))
	if service, err := manager.OpenService(WindowsServiceName); err == nil {
		result = errors.Join(result, service.Delete())
		service.Close()
	}
	result = errors.Join(result, removeOwnedTree(statedir.Base()))
	result = errors.Join(result, removeOwnedTree(filepath.Dir(filepath.Dir(WindowsBinaryPath()))))
	return result
}

// terminateInstalledProcesses ends every process whose image is the installed pb.exe, except this one.
func terminateInstalledProcesses(executable string) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	self := windows.GetCurrentProcessId()
	var result error
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID == self || !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(executable)) {
			continue
		}
		handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, entry.ProcessID)
		if err != nil {
			continue
		}
		buffer := make([]uint16, windows.MAX_LONG_PATH)
		size := uint32(len(buffer))
		if windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size) == nil && strings.EqualFold(filepath.Clean(windows.UTF16ToString(buffer[:size])), filepath.Clean(executable)) {
			if err := windows.TerminateProcess(handle, 1); err == nil {
				_, _ = windows.WaitForSingleObject(handle, 10_000)
			} else {
				result = errors.Join(result, err)
			}
		}
		_ = windows.CloseHandle(handle)
	}
	return result
}

// removeOwnedTree deletes root without following reparse points (a junction or link is removed itself, never its
// target). A file in use is scheduled for deletion at the next restart.
func removeOwnedTree(root string) error {
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || isReparsePoint(root) {
		return removeOrSchedule(root)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var result error
	for _, entry := range entries {
		result = errors.Join(result, removeOwnedTree(filepath.Join(root, entry.Name())))
	}
	return errors.Join(result, removeOrSchedule(root))
}

func isReparsePoint(path string) bool {
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	return err == nil && attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func removeOrSchedule(path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) {
		return err
	}
	// In use: move it aside (a running exe can be renamed) and delete it at the next restart.
	aside := path + ".delete-" + fmt.Sprint(time.Now().UnixNano())
	target := path
	if windows.MoveFileEx(windows.StringToUTF16Ptr(path), windows.StringToUTF16Ptr(aside), 0) == nil {
		target = aside
	}
	return windows.MoveFileEx(windows.StringToUTF16Ptr(target), nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
}
