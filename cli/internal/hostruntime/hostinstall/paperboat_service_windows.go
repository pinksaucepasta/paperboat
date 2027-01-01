//go:build windows

package hostinstall

// The Windows installation of the one-service design: exactly two services, Paperboat (paperboatd,
// LocalSystem) and PaperboatSshd (unchanged role), the binary in Program Files\Paperboat\bin, and the state under
// ProgramData\Paperboat (statedir). No generations, pinned copies, activator, updater or per-role services.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsbuild"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	winenv "github.com/pinksaucepasta/paperboat/cli/internal/windowsenvironment"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsfirewall"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/machinename"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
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
	// it (pb daemon start when it stopped), nothing else (no stop, no reconfigure, no delete).
	// Other local accounts (BU) keep the default read rights (sc query, pb status from a scheduled task).
	windowsServiceSDDL  = "D:(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;SY)(A;;CCDCLCSWRPWPDTLOCRSDRCWDWO;;;BA)(A;;CCLCSWLORPRC;;;IU)(A;;CCLCSWLOCRRC;;;BU)"
	windowsReadyTimeout = 2 * time.Minute
)

// windowsProgramFiles is the machine's Program Files folder; tests point it at a scratch folder.
var windowsProgramFiles = func() (string, error) { return windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0) }

// InstallService's steps that would start a real paperboatd or provision OpenSSH; tests replace them.
var (
	paperboatServiceName = WindowsServiceName
	startPaperboat       = startWindowsService
	waitPaperboatReady   = waitWindowsHostReady
	setupSSHD            = windowsopenssh.Setup
	removeSSHDService    = windowsopenssh.RemoveServiceOwned
	sshdServiceName      = windowsopenssh.ServiceName
	ensureMachinePath    = winenv.EnsureMachinePath
	removeMachinePath    = winenv.RemoveMachinePath
	adminStatusCall      = adminapi.Call
	allowFirewall        = func(ctx context.Context, program string) error {
		return windowsfirewall.Allow(ctx, service.ExecRunner{}, windowsfirewall.Group(windowsFirewallInstance), program)
	}
	removeFirewall = func(ctx context.Context) error {
		return windowsfirewall.Remove(ctx, service.ExecRunner{}, windowsfirewall.Group(windowsFirewallInstance))
	}
)

// windowsFirewallInstance names Paperboat's one firewall rule group ("Paperboat system", as the earlier installs').
const windowsFirewallInstance = "system"

// WindowsBinaryPath is the installed pb.exe: Program Files\Paperboat\bin\pb.exe (administrators-only writable). The
// folder comes from the machine's known folder, never the environment (an elevated process inherits its caller's).
func WindowsBinaryPath() string {
	root, err := windowsProgramFiles()
	if err != nil || !filepath.IsAbs(root) {
		root = `C:\Program Files`
	}
	return filepath.Join(root, "Paperboat", "bin", "pb.exe")
}

// installedBinaryPath is where the installer and uninstaller put pb.exe. Production is WindowsBinaryPath; tests
// point it at a temporary install root so InstallService and Uninstall can run whole, without a machine-wide
// Program Files folder or a real Paperboat service referring to it.
var installedBinaryPath = WindowsBinaryPath

// prepareWindowsBinaryDir creates Program Files\Paperboat and its bin\ protected, refusing a folder another account
// owns or a link in their place.
func prepareWindowsBinaryDir() error {
	bin := filepath.Dir(installedBinaryPath())
	for _, dir := range []string{filepath.Dir(bin), bin} {
		if err := ensureWindowsDirectoryDACL(dir, statedir.WindowsBinaryDACL); err != nil {
			return fmt.Errorf("preparing %s: %w", dir, err)
		}
	}
	return nil
}

// windowsServiceCommandLine is the service's ImagePath: always quoted, so a space in the path can never be read as a
// different program ("C:\Program.exe").
func windowsServiceCommandLine(executable string) string {
	return `"` + executable + `" daemon`
}

// windowsServiceConfig is the Paperboat service's configuration. It has its own service SID (unrestricted: LocalSystem
// keeps its rights), as PaperboatSshd and the earlier Paperboat services did; it starts at boot, not delayed.
func windowsServiceConfig(executable string) mgr.Config {
	return mgr.Config{
		ServiceType:      windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:        mgr.StartAutomatic,
		ErrorControl:     mgr.ErrorNormal,
		BinaryPathName:   windowsServiceCommandLine(executable),
		ServiceStartName: "LocalSystem",
		DisplayName:      windowsServiceDisplayName,
		Description:      windowsServiceDescription,
		SidType:          windows.SERVICE_SID_TYPE_UNRESTRICTED,
	}
}

// windowsServiceRecovery restarts paperboatd after every failure, backing off to a minute; SCM repeats
// the last action, so it never gives up. paperboatd exits non-zero to restart itself after an update
// (rootupdate), so non-crash failures count too.
func windowsServiceRecovery() []mgr.RecoveryAction {
	var actions []mgr.RecoveryAction
	for _, seconds := range []time.Duration{1, 2, 4, 9, 16, 25, 36, 49, 64} {
		actions = append(actions, mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: seconds * time.Second})
	}
	return actions
}

// InstallRequest is what the elevated installer knows: the invoking (login) user and the control URL.
type InstallRequest struct {
	User       string // DOMAIN\name or name, as Windows reports the elevating user
	UserSID    string
	Home       string
	ControlURL string
	// The installer copies only the pb.exe it runs from, pinned. SourceLength and SourceSHA256 (required) are the
	// digest the caller verified of it (installsource.Source): the pinned file must match, so a file swapped in
	// after the caller verified it is never installed.
	SourceLength int64
	SourceSHA256 string
	// EnrollmentCredential is the one-shot dashboard enrollment token of a pairing. The installer hands it to
	// paperboatd in root\enrollment.json (SYSTEM and Administrators only); paperboatd gives it to the host child on
	// stdin and deletes the file. Empty for an install without pairing.
	EnrollmentCredential string
	// MachineID, when set, makes the host child refuse a state enrolled as another machine.
	MachineID string
	// MachineName is the name pb pair --name chose; the host child enrolls with it. Empty: the computer's name.
	MachineName string
	// OwnerAccountID is the account the administrator confirmed the token enrols into. paperboatd hands the token
	// to the host child only after the server's signed statement for it, fetched by paperboatd, names this account.
	OwnerAccountID string
	OwnerEmail     string
	// NoMenuBar keeps the menu bar app off this computer (pb install --no-menu-bar, else the recorded choice).
	NoMenuBar bool
}

func validateInstallRequest(request InstallRequest) error {
	sid, err := windows.StringToSid(request.UserSID)
	if err != nil || sid == nil || !sid.IsValid() || sid.String() != request.UserSID {
		return fmt.Errorf("%w: the login user's SID is invalid", ErrInvalidRequest)
	}
	for _, service := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinLocalServiceSid, windows.WinNetworkServiceSid, windows.WinBuiltinAdministratorsSid} {
		if sid.IsWellKnown(service) {
			return fmt.Errorf("%w: the login user must be a person's account, not %s", ErrInvalidRequest, request.UserSID)
		}
	}
	if request.User == "" || len(request.User) > 256 || strings.ContainsAny(request.User, "\x00\r\n") {
		return fmt.Errorf("%w: the login user's name is invalid", ErrInvalidRequest)
	}
	if len(request.EnrollmentCredential) > maxWindowsEnrollment || strings.ContainsAny(request.EnrollmentCredential, "\x00\r\n\t ") || len(request.MachineID) > 256 || strings.ContainsAny(request.MachineID, "\x00\r\n") ||
		request.EnrollmentCredential != "" && (!wire.ValidAccountID(request.OwnerAccountID) || request.OwnerEmail == "" ||
			len(request.OwnerEmail) > 320 || strings.ContainsAny(request.OwnerEmail, "\x00\r\n")) {
		return fmt.Errorf("%w: the enrollment token is invalid", ErrInvalidRequest)
	}
	if request.MachineName != "" && machinename.Validate(request.MachineName) != nil {
		return fmt.Errorf("%w: the machine name is invalid", ErrInvalidRequest)
	}
	// Required, as on Unix: the pinned pb.exe must be the bytes the caller verified.
	if digest, err := hex.DecodeString(request.SourceSHA256); err != nil || len(digest) != sha256.Size || request.SourceSHA256 != strings.ToLower(request.SourceSHA256) || request.SourceLength < 1 || request.SourceLength > installsource.MaxBytes {
		return fmt.Errorf("%w: the executable to install has no verified digest", ErrInvalidRequest)
	}
	if request.Home != "" && (!filepath.IsAbs(request.Home) || strings.ContainsAny(request.Home, "\x00\r\n")) {
		return fmt.Errorf("%w: the login user's home is invalid", ErrInvalidRequest)
	}
	if err := ValidControlURL(request.ControlURL); err != nil {
		return err
	}
	return nil
}

// installRecord is root\install.json for request.
func installRecord(request InstallRequest, now time.Time) statedir.Install {
	return statedir.Install{
		LoginUser: request.User, UID: -1, GID: -1, SID: request.UserSID, Home: request.Home,
		ControlURL: request.ControlURL, Version: buildinfo.Version, Installed: now.UTC(), NoMenuBar: request.NoMenuBar,
	}
}

// InstallService installs Paperboat on this computer (elevated): binary, install record, state directories, the
// Paperboat and PaperboatSshd services; then starts Paperboat and waits until its host child is ready.
func InstallService(ctx context.Context, request InstallRequest) error {
	if err := windowsbuild.RefuseUnsupportedWindows(); err != nil {
		return err
	}
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	if err := validateInstallRequest(request); err != nil {
		return err
	}
	image, err := pinRunningImage()
	if err != nil {
		return err
	}
	defer image.close()
	if request.SourceSHA256 != "" && (image.length != request.SourceLength || image.sha256 != request.SourceSHA256) {
		return fmt.Errorf("%s changed after pb verified it; run the command again", image.path)
	}
	release, err := installlock.Try()
	if err != nil {
		return err
	}
	defer func() { _ = release() }() // a failed close still drops the lock with the handle
	manager, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("opening the Windows service manager: %w", err)
	}
	defer manager.Disconnect()
	return installWindows(ctx, manager, request, image)
}

// installWindows makes the installation's changes and records each with its undo, as the Unix install does: on a
// failure it undoes only what this attempt changed, in reverse order. A reinstall gets its previous pb.exe, install
// record, enrollment and service registration back, and its service is started again if this attempt stopped it.
// The managed SSH host keys and state stay: only a PaperboatSshd service this attempt created is removed, so the
// next install keeps this machine's SSH identity. The state directories stay for the same reason (ssh\ is in them).
func installWindows(ctx context.Context, manager *mgr.Mgr, request InstallRequest, image pinnedExecutable) (resultErr error) {
	var changes []installChange
	defer func() {
		if resultErr == nil {
			return
		}
		// Two service stops (a minute each), the restart (70 s) and the previous service's readiness (two minutes).
		if err := undoChanges(ctx, changes, 6*time.Minute); err != nil {
			resultErr = errors.Join(resultErr, err)
		}
	}()
	name, binary, sshd := paperboatServiceName, installedBinaryPath(), windowsSSHDConfig(request.UserSID)
	// Read before registerWindowsService sets automatic start: a reinstall keeps the owner's start type.
	ownerStart := windowsOwnerStartType(manager, name)
	previous, registered, err := readWindowsService(manager, name)
	if err != nil {
		return fmt.Errorf("reading the Paperboat service's registration: %w", err)
	}
	// Refused before anything is stopped or replaced.
	if registered && !ownsWindowsService(previous.config, binary) {
		return foreignServiceError(name, previous.config)
	}
	sshdPrevious, sshdRegistered, err := readWindowsService(manager, sshd.ServiceName)
	if err != nil {
		return fmt.Errorf("reading the %s service's registration: %w", sshd.ServiceName, err)
	}

	if root := filepath.Dir(filepath.Dir(binary)); !exists(root) {
		changes = append(changes, installChange{root, func(context.Context) error { return removeOwnedTree(root) }})
	}
	if err := prepareWindowsBinaryDir(); err != nil {
		return err
	}
	staged, err := stageWindowsBinary(image, binary)
	if err != nil {
		return fmt.Errorf("installing pb.exe: %w", err)
	}
	changes = append(changes, installChange{"the staged pb.exe", func(context.Context) error { return removeStaged(staged) }})
	// Replacing the binary of a running service (an install over an install): stopped only once the new one is
	// staged and verified, so a failed copy leaves it running. The marker first: the stopping paperboatd then tells
	// its host child to hand over to the next one's instead of stopping it; the next paperboatd removes it.
	_ = statedir.WriteRootFile(statedir.RestartingFile(), nil)
	stopped, err := stopWindowsServiceIfRunning(ctx, manager, name)
	if stopped {
		// Undone last, once pb.exe, the record and the registration are back: the previous installation runs again.
		changes = append(changes, installChange{"the stopped Paperboat service", func(ctx context.Context) (err error) {
			// The registration is back by now, and SCM refuses to start a disabled service (1058): start it manual and
			// put the owner's start type back after, as the forward path does.
			if previous.config.StartType == mgr.StartDisabled {
				if err := setWindowsServiceStartType(manager, name, mgr.StartManual); err != nil {
					return err
				}
				defer func() { err = errors.Join(err, setWindowsServiceStartType(manager, name, mgr.StartDisabled)) }()
			}
			if err := restartWindowsService(manager, name); err != nil {
				return err
			}
			return waitPaperboatReady(ctx, windowsReadyTimeout)
		}})
	}
	if err != nil {
		return fmt.Errorf("installing pb.exe: %w", err)
	}
	sshdStopped := false
	if staged != "" {
		// PaperboatSshd's service runs pb.exe too: it is stopped before the image changes and
		// setupWindowsSSHD starts it on the new one (a healthy running one would otherwise keep the old
		// image). Its undo runs after pb.exe's, so it starts again on the restored image.
		sshdStopped, err = stopWindowsServiceIfRunning(ctx, manager, sshd.ServiceName)
		if sshdStopped {
			changes = append(changes, installChange{"the stopped " + sshd.ServiceName + " service", func(context.Context) error {
				return restartWindowsService(manager, sshd.ServiceName)
			}})
		}
		if err != nil {
			return fmt.Errorf("installing pb.exe: %w", err)
		}
		if err := replaceWindowsFile(&changes, binary, func() error { return commitWindowsBinary(staged, binary) }); err != nil {
			return fmt.Errorf("installing pb.exe: %w", err)
		}
	}
	if err := registerWindowsCommand(ctx, &changes, binary, registered); err != nil {
		return err
	}

	// The directories are protected (and their owners checked) before the record is written into them.
	record := installRecord(request, time.Now())
	if err := PrepareWindowsStateDirs(record); err != nil {
		return fmt.Errorf("preparing the Paperboat state directories: %w", err)
	}
	if err := replaceWindowsFile(&changes, statedir.InstallFile(), func() error { return statedir.WriteInstall(record) }); err != nil {
		return fmt.Errorf("writing the install record: %w", err)
	}
	if request.EnrollmentCredential != "" {
		if err := replaceWindowsFile(&changes, WindowsEnrollmentFile(), func() error {
			return writeWindowsEnrollment(windowsEnrollment{Credential: request.EnrollmentCredential, MachineID: request.MachineID, Name: request.MachineName,
				OwnerAccountID: request.OwnerAccountID, OwnerEmail: request.OwnerEmail})
		}); err != nil {
			return fmt.Errorf("handing the enrollment to the Paperboat service: %w", err)
		}
	}

	changes = append(changes, installChange{"the Paperboat service registration", func(context.Context) error {
		if registered {
			return previous.restore(manager, name)
		}
		return deleteWindowsService(manager, name)
	}})
	if err := registerWindowsService(manager, name, binary); err != nil {
		return err
	}
	if err := keepSSHDForUndo(&changes, manager, sshd, sshdPrevious, sshdRegistered, sshdStopped); err != nil {
		return err
	}
	if err := setupWindowsSSHD(ctx, request.UserSID); err != nil {
		return err
	}
	changes = append(changes, installChange{"the started Paperboat service", func(ctx context.Context) error {
		_, err := stopWindowsServiceIfRunning(ctx, manager, name)
		return err
	}})
	if err := startPaperboat(ctx, manager, name); err != nil {
		return err
	}
	if ownerStart != 0 {
		if err := setWindowsServiceStartType(manager, name, ownerStart); err != nil {
			return fmt.Errorf("keeping the Paperboat service's start type (set it again in services.msc): %w", err)
		}
	}
	if err := waitPaperboatReady(ctx, windowsReadyTimeout); err != nil {
		return err
	}
	for _, path := range []string{binary, statedir.InstallFile(), WindowsEnrollmentFile(), filepath.Join(sshd.StateRoot, "sshd_config")} {
		_ = removeWindowsFile(previousCopy(path)) // best effort: a leftover is replaced by the next install
	}
	return nil
}

// keepSSHDForUndo records how to undo setupWindowsSSHD: a PaperboatSshd this attempt creates is removed (its host
// keys and state stay); one that was registered before, which setup repairs in place, gets its sshd_config (bytes and
// access list, kept by a hard link) back first, then is stopped, registered as it was and, if it ran, started again;
// startedLater (the binary step stopped it) leaves the start to that step's undo, which runs once pb.exe is back.
func keepSSHDForUndo(changes *[]installChange, manager *mgr.Mgr, sshd windowsopenssh.Config, previous windowsServiceState, registered, startedLater bool) error {
	if !registered {
		*changes = append(*changes, installChange{sshd.ServiceName, func(ctx context.Context) error { return removeSSHDService(ctx, sshd) }})
		return nil
	}
	*changes = append(*changes, installChange{sshd.ServiceName, func(ctx context.Context) error {
		if _, err := stopWindowsServiceIfRunning(ctx, manager, sshd.ServiceName); err != nil {
			return err
		}
		if err := previous.restore(manager, sshd.ServiceName); err != nil || !previous.running || startedLater {
			return err
		}
		return startWindowsService(ctx, manager, sshd.ServiceName)
	}})
	if err := keepPrevious(changes, filepath.Join(sshd.StateRoot, "sshd_config"), os.Link); err != nil {
		return fmt.Errorf("keeping %s's configuration: %w", sshd.ServiceName, err)
	}
	return nil
}

// replaceWindowsFile moves the file at path (if any) aside with keepPrevious and then writes the new file.
func replaceWindowsFile(changes *[]installChange, path string, write func() error) error {
	if err := keepPrevious(changes, path, moveWindowsFile); err != nil {
		return err
	}
	return write()
}

// keepPrevious keeps the file at path (if any) as previousCopy(path) through keep (a move, or a hard link when a
// step out of our hands replaces the file) and records the undo in changes: it deletes the file then at path (renamed
// aside first when Windows keeps it open, as it does a running pb.exe) and moves the previous one back. A second undo
// changes nothing.
func keepPrevious(changes *[]installChange, path string, keep func(from, to string) error) error {
	previous := previousCopy(path)
	if err := removeWindowsFile(previous); err != nil { // one a failed undo, or a running image, left behind
		return fmt.Errorf("removing %s: %w", previous, err)
	}
	kept := true
	if err := keep(path, previous); errors.Is(err, os.ErrNotExist) {
		kept = false
	} else if err != nil {
		return fmt.Errorf("keeping the previous %s: %w", path, err)
	}
	*changes = append(*changes, installChange{path, func(context.Context) error {
		if kept && !exists(previous) {
			return nil // already put back
		}
		if err := removeWindowsFile(path); err != nil || !kept {
			return err
		}
		return moveWindowsFile(previous, path)
	}})
	return nil
}

// moveWindowsFile renames from to to, refusing to replace a file at to.
func moveWindowsFile(from, to string) error {
	return windows.MoveFileEx(windows.StringToUTF16Ptr(from), windows.StringToUTF16Ptr(to), windows.MOVEFILE_WRITE_THROUGH)
}

// removeWindowsFile deletes path; a file Windows keeps open (a running pb.exe) is renamed aside and deleted at the
// next restart, so the name is free at once. A missing file is not an error.
func removeWindowsFile(path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return deleteAtRestart(path)
}

// windowsServiceState is what an install may change about a registered service, read before it does.
type windowsServiceState struct {
	config      mgr.Config
	recovery    []mgr.RecoveryAction
	resetPeriod uint32
	nonCrash    bool
	dacl        *windows.ACL
	running     bool
}

// readWindowsService reads the service name's state; found is false when there is none.
func readWindowsService(manager *mgr.Mgr, name string) (state windowsServiceState, found bool, err error) {
	current, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return windowsServiceState{}, false, nil
	}
	if err != nil {
		return windowsServiceState{}, false, err
	}
	defer current.Close()
	if state.config, err = current.Config(); err != nil {
		return windowsServiceState{}, false, err
	}
	if state.recovery, err = current.RecoveryActions(); err != nil {
		return windowsServiceState{}, false, err
	}
	if state.resetPeriod, err = current.ResetPeriod(); err != nil {
		return windowsServiceState{}, false, err
	}
	if state.nonCrash, err = current.RecoveryActionsOnNonCrashFailures(); err != nil {
		return windowsServiceState{}, false, err
	}
	descriptor, err := windows.GetSecurityInfo(current.Handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return windowsServiceState{}, false, err
	}
	if state.dacl, _, err = descriptor.DACL(); err != nil {
		return windowsServiceState{}, false, err
	}
	status, err := current.Query()
	if err != nil {
		return windowsServiceState{}, false, err
	}
	state.running = status.State == svc.Running || status.State == svc.StartPending
	return state, true, nil
}

// restore puts back the registration (configuration, recovery and access list) read by readWindowsService; whether
// the service runs is the caller's.
func (state windowsServiceState) restore(manager *mgr.Mgr, name string) error {
	current, err := manager.OpenService(name)
	if err != nil {
		return err
	}
	defer current.Close()
	if err := current.UpdateConfig(state.config); err != nil {
		return err
	}
	if len(state.recovery) == 0 {
		err = current.ResetRecoveryActions()
	} else {
		err = current.SetRecoveryActions(state.recovery, state.resetPeriod)
	}
	if err != nil {
		return err
	}
	if err := current.SetRecoveryActionsOnNonCrashFailures(state.nonCrash); err != nil {
		return err
	}
	return windows.SetSecurityInfo(current.Handle, windows.SE_SERVICE, windows.DACL_SECURITY_INFORMATION, nil, nil, state.dacl, nil)
}

// deleteWindowsService removes the service name; SCM deletes it once it has stopped. One already gone is not an error.
func deleteWindowsService(manager *mgr.Mgr, name string) error {
	current, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer current.Close()
	if err := current.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return err
	}
	return nil
}

// windowsOwnerStartType is the start type the owner gave an installed Paperboat service instead of
// automatic (manual or disabled), or 0 for a first install or an automatic service. A reinstall starts
// the service on automatic (SCM refuses to start a disabled one), then puts this back.
func windowsOwnerStartType(manager *mgr.Mgr, name string) uint32 {
	current, err := manager.OpenService(name)
	if err != nil {
		return 0
	}
	defer current.Close()
	config, err := current.Config()
	if err != nil || config.StartType == mgr.StartAutomatic {
		return 0
	}
	return config.StartType
}

// ServiceDisabled reports that the owner set the Paperboat service to manual or disabled start: the automatic
// updater leaves such a machine as it is (as a disabled systemd unit). An unreadable service is not disabled.
func ServiceDisabled(context.Context) bool {
	manager, err := mgr.Connect()
	if err != nil {
		return false
	}
	defer manager.Disconnect()
	return windowsOwnerStartType(manager, WindowsServiceName) != 0
}

// UpdateRestartBlocked refuses an update that would leave the machine offline: paperboatd swaps pb.exe
// and exits for the service manager's recovery restart, which it refuses for a disabled service. The
// update keeps the owner's start type, so it names the change instead.
func UpdateRestartBlocked(context.Context) error {
	manager, err := mgr.Connect()
	if err != nil {
		return nil // unreadable is not disabled, as ServiceDisabled
	}
	defer manager.Disconnect()
	return windowsRestartRefusal(windowsOwnerStartType(manager, WindowsServiceName))
}

func windowsRestartRefusal(startType uint32) error {
	if startType != mgr.StartDisabled {
		return nil
	}
	return fmt.Errorf("the %s service is disabled, so Windows would not start the updated version and this machine would stay offline; nothing was changed. Allow it to start (it still will not start at boot) from an administrator PowerShell: Set-Service %s -StartupType Manual, then run pb update again", WindowsServiceName, WindowsServiceName)
}

// setWindowsServiceStartType changes only the service's start type.
func setWindowsServiceStartType(manager *mgr.Mgr, name string, startType uint32) error {
	current, err := manager.OpenService(name)
	if err != nil {
		return err
	}
	defer current.Close()
	return windows.ChangeServiceConfig(current.Handle, windows.SERVICE_NO_CHANGE, startType, windows.SERVICE_NO_CHANGE, nil, nil, nil, nil, nil, nil, nil)
}

// stageWindowsBinary copies the pinned pb.exe to target+".new" (in the protected bin folder) and returns that path,
// or "" when the pinned file is target itself (by file ID: any spelling of its path). The copy's bytes must hash to
// the pinned digest.
func stageWindowsBinary(source pinnedExecutable, target string) (string, error) {
	same, err := sameWindowsFile(windows.Handle(source.file.Fd()), target)
	if same || err != nil && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	staged := target + ".new"
	_ = os.Remove(staged)
	out, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return "", err
	}
	length, sum, err := source.copyTo(out)
	if err == nil && (length != source.length || sum != source.sha256) {
		err = fmt.Errorf("the copied pb.exe is not the verified one (was %s changed during the install?)", source.path)
	}
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return "", errors.Join(err, os.Remove(staged))
	}
	return staged, nil
}

// removeStaged deletes a staged copy that will not be installed.
func removeStaged(staged string) error {
	if staged == "" {
		return nil
	}
	if err := os.Remove(staged); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// commitWindowsBinary moves the staged copy over target ("" leaves target as it is) and takes its ownership.
func commitWindowsBinary(staged, target string) error {
	if staged == "" {
		return nil
	}
	if err := windows.MoveFileEx(windows.StringToUTF16Ptr(staged), windows.StringToUTF16Ptr(target), windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return err
	}
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(target), windows.READ_CONTROL|windows.WRITE_OWNER, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	return takeOwnershipIfCreated(handle, target, true)
}

// registerWindowsService creates or updates the service name (WindowsServiceName; tests use their own) to exactly
// windowsServiceConfig, its recovery and its DACL.
func registerWindowsService(manager *mgr.Mgr, name, executable string) error {
	config := windowsServiceConfig(executable)
	current, err := manager.OpenService(name)
	if err == nil {
		existing, err := current.Config()
		if err != nil {
			current.Close()
			return fmt.Errorf("reading the existing %s service: %w", name, err)
		}
		if !ownsWindowsService(existing, executable) {
			current.Close()
			return foreignServiceError(name, existing)
		}
	} else if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		current, err = manager.CreateService(name, executable, config, "daemon")
		if err != nil {
			return fmt.Errorf("registering the Paperboat service: %w", err)
		}
	} else {
		return fmt.Errorf("opening the %s service: %w", name, err)
	}
	defer current.Close()
	// CreateService quotes only paths with spaces; set the exact, always-quoted command line (and the SID type).
	if err := current.UpdateConfig(config); err != nil {
		return fmt.Errorf("configuring the Paperboat service: %w", err)
	}
	// Read back: SCM may accept an incomplete update (an empty Dependencies list, for one, leaves the old one).
	if got, err := current.Config(); err != nil || got.BinaryPathName != config.BinaryPathName || got.StartType != mgr.StartAutomatic ||
		got.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS || got.ErrorControl != mgr.ErrorNormal || got.DelayedAutoStart ||
		len(got.Dependencies) != 0 || !isWindowsSystemAccount(got.ServiceStartName) || got.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED {
		return fmt.Errorf("the Paperboat service did not keep its configuration (%+v): %w", got, err)
	}
	// A short reset period restarts the ladder after a minute of uptime, so crashes spread over a day do
	// not exhaust it.
	if err := current.SetRecoveryActions(windowsServiceRecovery(), service.WindowsRecoveryResetSeconds); err != nil {
		return fmt.Errorf("setting the Paperboat service's recovery: %w", err)
	}
	if err := current.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("setting the Paperboat service's recovery: %w", err)
	}
	return setWindowsServiceDACL(current.Handle, windowsServiceSDDL)
}

// ownsWindowsService: an existing registration is Paperboat's only when it runs this executable as LocalSystem. Only
// administrators write that executable's folder; a same-name service running anything else is refused, not taken
// over. The arguments are rewritten anyway.
func ownsWindowsService(config mgr.Config, executable string) bool {
	if strings.TrimSpace(config.BinaryPathName) == "" {
		return false // CommandLineToArgvW reads a blank command line as this process's own image
	}
	arguments, err := windows.DecomposeCommandLine(config.BinaryPathName)
	return err == nil && len(arguments) > 0 && strings.EqualFold(filepath.Clean(arguments[0]), filepath.Clean(executable)) &&
		isWindowsSystemAccount(config.ServiceStartName)
}

// isWindowsSystemAccount: the names SCM may report for LocalSystem.
func isWindowsSystemAccount(name string) bool {
	for _, system := range []string{"LocalSystem", `.\LocalSystem`, "SYSTEM", `NT AUTHORITY\SYSTEM`} {
		if strings.EqualFold(name, system) {
			return true
		}
	}
	return false
}

func foreignServiceError(name string, config mgr.Config) error {
	return fmt.Errorf("a service named %s that is not Paperboat's already exists (it runs %q as %q); remove it, then install again",
		name, config.BinaryPathName, config.ServiceStartName)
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
	config.ServiceExecutable = installedBinaryPath()
	config.ServiceName = sshdServiceName
	config.StateRoot = filepath.Join(statedir.Base(), "ssh")
	return config
}

func setupWindowsSSHD(ctx context.Context, userSID string) error {
	if _, err := setupSSHD(ctx, windowsSSHDConfig(userSID)); err != nil {
		return fmt.Errorf("setting up PaperboatSshd: %w; %s", err, windowsSSHDAdvice(err))
	}
	return nil
}

// windowsSSHDAdvice is what the user can do about a failed PaperboatSshd setup, by kind of failure. It names no path
// or account: the cause before it carries what the setup could tell.
func windowsSSHDAdvice(err error) string {
	switch {
	case errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION):
		return "close the program that has the OpenSSH files open (an ssh or sftp session, an editor), then run the command again"
	case errors.Is(err, windowsopenssh.ErrServiceOwnership) || errors.Is(err, windowsopenssh.ErrConflictingInstall) ||
		errors.Is(err, windowsopenssh.ErrUntrustedBinary) || errors.Is(err, windowsopenssh.ErrVersionMismatch):
		return "another OpenSSH installation or service is in the way: run `pb doctor --repair` as an administrator, " +
			"or remove that installation, then run the command again"
	case errors.Is(err, windowsopenssh.ErrInstallerUnavailable) || errors.Is(err, windowsopenssh.ErrInstallFailed) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return "Microsoft OpenSSH could not be set up (through winget or Microsoft's installer from GitHub): make sure " +
			"the network allows the download, then run the command again"
	default:
		return "run `pb doctor --repair` as an administrator, then run the command again"
	}
}

// RepairWindowsSSHD is `pb doctor --repair`'s PaperboatSshd step, run by paperboatd as SYSTEM.
func RepairWindowsSSHD(ctx context.Context, userSID string) error {
	if _, err := windowsopenssh.Repair(ctx, windowsSSHDConfig(userSID)); err != nil {
		return fmt.Errorf("repairing PaperboatSshd: %w", err)
	}
	return nil
}

// RestartWindowsSSHD starts PaperboatSshd again, so its service process runs the pb.exe installed now (paperboatd's
// restart after an update or a rollback replaced it). Only Paperboat's own registration is touched; one the owner
// disabled is left alone; any other is (re)started even when it was down (a failed update may have stopped it). A
// stop still pending is waited out, and it returns once the service runs.
func RestartWindowsSSHD(ctx context.Context) error {
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	return restartOwnedService(ctx, manager, sshdServiceName, installedBinaryPath())
}

func restartOwnedService(ctx context.Context, manager *mgr.Mgr, name, executable string) error {
	current, found, err := readWindowsService(manager, name)
	if err != nil || !found {
		return err
	}
	if !ownsWindowsService(current.config, executable) {
		return foreignServiceError(name, current.config)
	}
	if current.config.StartType == mgr.StartDisabled {
		return nil
	}
	if err := restartWindowsService(manager, name); err != nil {
		return err
	}
	// Its own bound, as restartWindowsService's: a caller's deadline spent waiting out a pending stop must not leave
	// the service unconfirmed.
	waitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return waitWindowsServiceRunning(waitCtx, manager, name)
}

// waitWindowsServiceRunning waits until the service reports running.
func waitWindowsServiceRunning(ctx context.Context, manager *mgr.Mgr, name string) error {
	current, err := manager.OpenService(name)
	if err != nil {
		return err
	}
	defer current.Close()
	for {
		status, err := current.Query()
		if err != nil {
			return err
		}
		switch status.State {
		case svc.Running:
			return nil
		case svc.Stopped:
			return fmt.Errorf("the %s service stopped while starting", name)
		}
		select {
		case <-ctx.Done():
			return windowsServiceStartWaitError(name, status.State, ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// windowsServiceStartWaitError names the service and the state it is stuck in: a bare deadline told a Windows test
// machine's operator nothing about which service never left StartPending.
func windowsServiceStartWaitError(name string, state svc.State, cause error) error {
	return fmt.Errorf("the %s service did not start: it is still %s (check it with: sc.exe queryex %s): %w",
		name, windowsServiceStateText(state), name, cause)
}

func windowsServiceStateText(state svc.State) string {
	switch state {
	case svc.StartPending:
		return "start pending"
	case svc.StopPending:
		return "stop pending"
	case svc.ContinuePending:
		return "continue pending"
	case svc.PausePending:
		return "pause pending"
	case svc.Paused:
		return "paused"
	}
	return fmt.Sprintf("in state %d", state)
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

// stopWindowsServiceIfRunning stops the service and waits until it has stopped. stopped is whether it was running (or
// stopping) when called, so a caller that then fails can start it again.
func stopWindowsServiceIfRunning(ctx context.Context, manager *mgr.Mgr, name string) (stopped bool, err error) {
	current, err := manager.OpenService(name)
	if err != nil {
		return false, nil // not installed
	}
	defer current.Close()
	status, err := current.Query()
	if err != nil || status.State == svc.Stopped {
		return false, err
	}
	var refusal error
	deadline := time.Now().Add(60 * time.Second)
	for {
		if status.State == svc.Stopped {
			return true, nil
		}
		if status.State != svc.StopPending {
			// A service mid-transition (start pending) refuses the stop: it is sent again on the next turn.
			if _, refusal = current.Control(svc.Stop); refusal != nil && !service.WindowsStopRefusalIsTransient(refusal) {
				return false, fmt.Errorf("stopping the %s service: %w", name, refusal)
			}
		}
		if !time.Now().Before(deadline) {
			if refusal != nil {
				return true, fmt.Errorf("the %s service did not stop: %w", name, refusal)
			}
			return true, fmt.Errorf("the %s service did not stop", name)
		}
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		if status, err = current.Query(); err != nil {
			return true, err
		}
	}
}

// restartWindowsService starts the service again after an install stopped it and then failed: a stop still pending
// (the install's context ended while waiting) finishes first, under its own bound.
func restartWindowsService(manager *mgr.Mgr, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
	defer cancel()
	if _, err := stopWindowsServiceIfRunning(ctx, manager, name); err != nil {
		return err
	}
	return startWindowsService(ctx, manager, name)
}

// windowsHostServing is the Unix readyFrom rule: the host child answers, or the machine is switched off (`pb service
// stop`, signed out) and paperboatd answering is all an install can wait for; a reinstall over it must succeed.
func windowsHostServing(status adminapi.Status) bool { return status.HostReady || !status.Online }

// registerWindowsCommand puts pb on the machine PATH and allows it through Windows Firewall, each with its undo. A
// first install's undo removes them; a reinstall's keeps them (the previous install's entries, for the same path).
func registerWindowsCommand(ctx context.Context, changes *[]installChange, binary string, reinstall bool) error {
	dir := filepath.Dir(binary)
	if !reinstall {
		*changes = append(*changes, installChange{"pb on the machine PATH", func(context.Context) error { return removeMachinePath(dir) }})
	}
	if err := ensureMachinePath(dir); err != nil {
		return fmt.Errorf("putting pb on the machine PATH: %w", err)
	}
	if !reinstall {
		*changes = append(*changes, installChange{"the Windows Firewall rule", removeFirewall})
	}
	if err := allowFirewall(ctx, binary); err != nil {
		return fmt.Errorf("allowing pb through Windows Firewall (run pb doctor from an elevated prompt): %w", err)
	}
	return nil
}

// waitWindowsHostReady asks paperboatd for its status until the host child answers.
func waitWindowsHostReady(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := "the Paperboat service did not answer"
	for {
		response, err := adminStatusCall(ctx, adminapi.Request{Op: adminapi.OpStatus})
		if err == nil && response.OK {
			var status adminapi.Status
			if decodeErr := json.Unmarshal(response.Result, &status); decodeErr == nil {
				if windowsHostServing(status) {
					return nil
				}
				last = "Paperboat started but is not connected yet"
				if status.HostFailure != "" {
					last = "Paperboat started but its host process is not ready: " + status.HostFailure
				}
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
// children, and also when paperboatd is already down. It removes only fixed, owned paths: the two
// services, the processes started from the installed pb.exe (sessions owners outlive the service),
// ProgramData\Paperboat and the binary directory. A file Windows keeps open (the running pb.exe) is renamed aside and
// deleted at the next restart.
func Uninstall(ctx context.Context) error {
	if err := UninstallReportingRestart(ctx); err != ErrRemovalAtRestart {
		return err
	}
	return nil
}

// UninstallReportingRestart is Uninstall for the Windows uninstall helper, which tells the user a restart finishes the
// removal: it returns exactly ErrRemovalAtRestart when everything else was removed but files in use were left to the
// next restart.
func UninstallReportingRestart(ctx context.Context) error {
	return uninstall(ctx, removeOwnedTreeAtRestart, func() (bool, error) { return removeSetAside(asideAttempts) })
}

// UninstallBeforeHelper is Uninstall for the installed pb.exe itself: what it holds open is only renamed aside, for the
// cleanup helper to remove once it ended (UninstallReportingRestart), or RemoveSetAsideAtRestart when none starts.
func UninstallBeforeHelper(ctx context.Context) error {
	err := uninstall(ctx, func(root string) (bool, error) {
		_, err := removeOwnedTreeInUse(root)
		return false, err
	}, func() (bool, error) { return false, nil })
	if err != ErrRemovalAtRestart { // that one alone: another program holds state open, as in Uninstall
		return err
	}
	return nil
}

// RemoveSetAsideAtRestart leaves what UninstallBeforeHelper renamed aside to the next restart.
func RemoveSetAsideAtRestart() error {
	_, err := removeSetAside(1)
	return err
}

// asideAttempts, a second apart: a program's file can stay in use for a moment after it ended.
const asideAttempts = 10

var setAsideName = lazyre.New(`(?i)^Paperboat(\.delete-[0-9]+)+$`)

// removeSetAside removes the program folders an uninstall renamed aside, next to the installed one. The last attempt leaves what is
// still in use to the restart.
func removeSetAside(attempts int) (atRestart bool, _ error) {
	return removeSetAsideIn(filepath.Dir(filepath.Dir(filepath.Dir(installedBinaryPath()))), attempts)
}

func removeSetAsideIn(parent string, attempts int) (atRestart bool, _ error) {
	for attempt := 1; ; attempt++ {
		entries, err := os.ReadDir(parent)
		if err != nil {
			return false, err
		}
		var result error
		inUse := false
		for _, entry := range entries {
			if !setAsideName.MatchString(entry.Name()) {
				continue
			}
			path := filepath.Join(parent, entry.Name())
			if attempt < attempts {
				left, err := removeOwnedTreeInUse(path)
				inUse, result = inUse || len(left) > 0, errors.Join(result, err)
				continue
			}
			left, err := removeOwnedTreeAtRestart(path)
			atRestart, result = atRestart || left, errors.Join(result, err)
		}
		if result != nil || !inUse {
			return atRestart, result
		}
		//paperboat:allow-source-policy sleep owner=hostinstall reason=bounded-wait-for-set-aside-files
		time.Sleep(time.Second)
	}
}

func uninstall(ctx context.Context, removeProgram func(root string) (atRestart bool, _ error), removeAside func() (atRestart bool, _ error)) error {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	release, err := installlock.Try()
	if err != nil {
		return err
	}
	defer func() { _ = release() }()
	var result error
	install, err := statedir.ReadInstall()
	if err != nil && !errors.Is(err, statedir.ErrNotInstalled) {
		// Keep removing: the SID only names PaperboatSshd's key owner, which RemoveServiceOwned does not need.
		result = fmt.Errorf("reading the install record: %w", err)
	}
	manager, err := mgr.Connect()
	if err != nil {
		return errors.Join(result, fmt.Errorf("opening the Windows service manager: %w", err))
	}
	defer manager.Disconnect()
	result = errors.Join(result, removeFirewall(ctx), removeMachinePath(filepath.Dir(installedBinaryPath())))
	config := windowsSSHDConfig(install.SID)
	sshdErr, err := stopInstalledPrograms(
		func() error { _, err := stopWindowsServiceIfRunning(ctx, manager, WindowsServiceName); return err },
		func() error { return removeSSHDService(ctx, config) },
		func() error { return terminateInstalledProcesses(installedBinaryPath()) })
	result = errors.Join(result, err, removeTray(ctx))
	result = errors.Join(result, cleanLoginUserHome(ctx, install))
	result = errors.Join(result, sshdErr, windowsopenssh.RemovePaperboatState(ctx, config))
	result = errors.Join(result, deleteWindowsService(manager, WindowsServiceName))
	result = errors.Join(result, waitWindowsServicesGone(ctx, func() []string {
		return registeredWindowsServices(manager, WindowsServiceName, config.ServiceName)
	}, windowsServicesGoneTimeout, 250*time.Millisecond))
	stateAtRestart, err := removeOwnedTreeAtRestart(statedir.Base())
	result = errors.Join(result, err)
	if sshdErr != nil {
		// A PaperboatSshd still registered runs this pb.exe: keep the binary rather than leave a broken service.
		return errors.Join(result, errors.New("pb.exe was kept because PaperboatSshd could not be removed"))
	}
	binaryAtRestart, err := removeProgram(filepath.Dir(filepath.Dir(installedBinaryPath())))
	result = errors.Join(result, err)
	asideAtRestart, err := removeAside()
	result = errors.Join(result, err)
	if result == nil && (stateAtRestart || binaryAtRestart || asideAtRestart) {
		return ErrRemovalAtRestart
	}
	return result
}

const windowsServicesGoneTimeout = 30 * time.Second

// registeredWindowsServices names those of names SCM still lists (one marked for deletion is listed until its last
// handle closes).
func registeredWindowsServices(manager *mgr.Mgr, names ...string) []string {
	var present []string
	for _, name := range names {
		if current, err := manager.OpenService(name); err == nil {
			current.Close()
			present = append(present, name)
		} else if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			present = append(present, name) // unreadable is not gone
		}
	}
	return present
}

// waitWindowsServicesGone polls present every tick until it lists nothing; after timeout it names what is left, so
// an uninstall never reports success while SCM still holds a Paperboat service.
func waitWindowsServicesGone(ctx context.Context, present func() []string, timeout, tick time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		left := present()
		if len(left) == 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("the %s service is still registered %s after it was deleted (close services.msc and Task Manager, then run pb uninstall again)",
				strings.Join(left, " and "), timeout)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for the %s service to be removed: %w", strings.Join(left, " and "), ctx.Err())
		case <-time.After(tick):
		}
	}
}

// windowsProcess is a process of the snapshot: its ID, its parent's and its image's file name.
type windowsProcess struct {
	id, parent uint32
	exe        string
}

// installedImageCandidates selects the processes named like exe that an uninstall may end: never self or an
// ancestor of self (the elevated bridge that waits for this uninstall can itself run the installed pb.exe).
func installedImageCandidates(processes []windowsProcess, self uint32, exe string) []uint32 {
	parents := make(map[uint32]uint32, len(processes))
	for _, process := range processes {
		parents[process.id] = process.parent
	}
	protected := map[uint32]bool{}
	for id := self; id != 0 && !protected[id]; id = parents[id] {
		protected[id] = true
	}
	var ids []uint32
	for _, process := range processes {
		if !protected[process.id] && strings.EqualFold(process.exe, exe) {
			ids = append(ids, process.id)
		}
	}
	return ids
}

// stopInstalledPrograms stops what runs the installed pb.exe: the Paperboat service, then
// PaperboatSshd through the service manager (stopped and deleted), and only then every remaining
// pb.exe process. PaperboatSshd's wrapper is pb.exe: killed while its service ran, the service manager
// would count a crash and restart it mid-removal. sshdErr is PaperboatSshd's removal, which decides
// whether pb.exe may go.
func stopInstalledPrograms(stopPaperboat, removeSSHD, terminate func() error) (sshdErr, err error) {
	err = stopPaperboat()
	sshdErr = removeSSHD()
	return sshdErr, errors.Join(err, terminate())
}

// IsInstalledImage reports whether image runs from the file at installed, also one an update or an install moved aside
// while it ran: pb.old-<version>.exe, .pb.exe.pb-install-previous and pb.exe.delete-<time> for pb.exe,
// Paperboat.old-<time>.exe for the menu bar app. Only SYSTEM and Administrators write that folder.
func IsInstalledImage(image, installed string) bool {
	image, installed = filepath.Clean(image), filepath.Clean(installed)
	if strings.EqualFold(image, installed) {
		return true
	}
	aside := map[string]string{"pb.exe": "pb.", "paperboat.exe": "paperboat.old-"}[strings.ToLower(filepath.Base(installed))]
	name := strings.ToLower(strings.TrimPrefix(filepath.Base(image), "."))
	return aside != "" && strings.EqualFold(filepath.Dir(image), filepath.Dir(installed)) && strings.HasPrefix(name, aside)
}

// terminateInstalledProcesses ends every process whose image is installed at executable (IsInstalledImage), except this
// one and its ancestors. SeDebugPrivilege reaches those of other signed-in accounts.
func terminateInstalledProcesses(executable string) error {
	ran := false
	err := windowssecurity.WithDebugPrivilege(func() error {
		ran = true
		return sweepInstalledProcesses(executable)
	})
	if !ran {
		return sweepInstalledProcesses(executable) // not held (a policy took it away): end what can be opened
	}
	return err
}

func sweepInstalledProcesses(executable string) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var processes []windowsProcess
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		processes = append(processes, windowsProcess{entry.ProcessID, entry.ParentProcessID, windows.UTF16ToString(entry.ExeFile[:])})
	}
	var result error
	for _, id := range installedImageCandidates(processes, windows.GetCurrentProcessId(), filepath.Base(executable)) {
		if err := terminateInstalledProcess(id, executable); err != nil {
			result = errors.Join(result, fmt.Errorf("ending the %s process %d failed; restart this computer to end it: %w", filepath.Base(executable), id, err))
		}
	}
	return result
}

// terminateInstalledProcess ends process id if it runs the installed file, and waits for it.
func terminateInstalledProcess(id uint32, executable string) error {
	query, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, id)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil // it ended
	}
	if err != nil {
		// Unknown whose it is, so neither ours nor a failure: a file it holds is reported by the removal.
		fmt.Fprintf(os.Stderr, "Could not check whether process %d (%s) is Paperboat's, so it was left running: %v\n", id, filepath.Base(executable), err)
		return nil
	}
	defer windows.CloseHandle(query) // held to the end, so the ID is not reused
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buffer))
	if windows.QueryFullProcessImageName(query, 0, &buffer[0], &size) != nil || !IsInstalledImage(windows.UTF16ToString(buffer[:size]), executable) {
		return nil
	}
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, id)
	if err == nil {
		defer windows.CloseHandle(handle)
		err = windows.TerminateProcess(handle, 1)
	}
	if err != nil {
		var code uint32
		if windows.GetExitCodeProcess(query, &code) == nil && code != 259 { // 259: STILL_ACTIVE
			return nil
		}
		return err
	}
	if event, err := windows.WaitForSingleObject(handle, 10_000); event != windows.WAIT_OBJECT_0 {
		return errors.Join(errors.New("it did not end within 10 seconds"), err)
	}
	return nil
}

// removeOwnedTree deletes root, which SYSTEM or Administrators must own, by handle: every directory is listed
// through its own handle and every child opened relative to it without following a reparse point, so a name swapped
// while it runs cannot redirect the delete outside root (a junction or link is deleted itself, never its target).
// A file Windows keeps open (the running pb.exe) is renamed aside and deleted at the next restart.
func removeOwnedTree(root string) error {
	_, err := removeOwnedTreeAtRestart(root)
	return err
}

// removeOwnedTreeAtRestart is removeOwnedTree that also reports whether something in use was left to the restart.
func removeOwnedTreeAtRestart(root string) (atRestart bool, _ error) {
	inUse, err := removeOwnedTreeInUse(root)
	// Registered only now that every rename aside is done, so each entry names where it lies at the restart; the
	// list is post-order (files before their folder), the order Windows needs to empty each folder before it.
	for _, path := range inUse {
		if registerErr := deleteWindowsFileAtRestart(windows.StringToUTF16Ptr(path)); registerErr != nil {
			err = errors.Join(err, fmt.Errorf("registering %s for deletion at the next restart (delete it by hand after one): %w", path, registerErr))
		}
	}
	return len(inUse) > 0, err
}

// removeOwnedTreeInUse is removeOwnedTree that only renames aside what is in use, and returns it (removeWindowsTree).
func removeOwnedTreeInUse(root string) (inUse []string, _ error) {
	handle, err := openWindowsDirectoryNoFollow(root, windowsRemoveAccess)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(handle)
	if err := requireTrustedOwner(handle, root); err != nil {
		return nil, err
	}
	return removeWindowsTree(handle, root, 0)
}

const windowsRemoveAccess = windows.DELETE | windows.READ_CONTROL | windows.FILE_LIST_DIRECTORY | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE

// removeWindowsTree deletes the opened object at path and, for a plain directory, everything under it first. It
// returns what is still in use, in post-order, by the names it has after its own and its parents' renames aside.
func removeWindowsTree(handle windows.Handle, path string, depth int) ([]string, error) {
	var inUse []string
	var result error
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(handle, &info)
	if err == nil && info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 && info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		inUse, err = removeWindowsChildren(handle, path, depth)
	}
	result = errors.Join(result, err)
	aside, err := deleteWindowsHandle(handle, path)
	if err != nil {
		return inUse, errors.Join(result, err)
	}
	if aside == "" {
		return inUse, result
	}
	for i, child := range inUse {
		inUse[i] = aside + strings.TrimPrefix(child, path)
	}
	return append(inUse, aside), result
}

func removeWindowsChildren(directory windows.Handle, path string, depth int) ([]string, error) {
	if depth > maxWindowsUserTreeDepth {
		return nil, fmt.Errorf("%s is nested too deeply", path)
	}
	entries, err := listWindowsDirectory(directory)
	if err != nil {
		return nil, err
	}
	var inUse []string
	var result error
	for _, entry := range entries {
		childPath := filepath.Join(path, entry.name)
		child, err := openWindowsChild(directory, entry.name, windowsRemoveAccess)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		childInUse, err := removeWindowsTree(child, childPath, depth+1)
		windows.CloseHandle(child)
		inUse = append(inUse, childInUse...)
		result = errors.Join(result, err)
	}
	return inUse, result
}

// deleteWindowsHandle deletes the opened object (POSIX semantics: the name goes at once even while open elsewhere).
// What Windows keeps (a running exe can only be renamed, and then its folder is not empty) is moved aside so its
// name is free for a reinstall, and returned (aside, or path if the rename failed) for deletion at the next restart.
// Only the administrators-only binary folder holds running images, so this path-based rename cannot be redirected.
func deleteWindowsHandle(handle windows.Handle, path string) (string, error) {
	info := struct{ Flags uint32 }{windows.FILE_DISPOSITION_DELETE | windows.FILE_DISPOSITION_POSIX_SEMANTICS | windows.FILE_DISPOSITION_IGNORE_READONLY_ATTRIBUTE}
	err := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfoEx, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err == nil {
		return "", nil
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) {
		return "", fmt.Errorf("deleting %s: %w", path, err)
	}
	aside := path + ".delete-" + fmt.Sprint(time.Now().UnixNano())
	if windows.MoveFileEx(windows.StringToUTF16Ptr(path), windows.StringToUTF16Ptr(aside), 0) != nil {
		return path, nil
	}
	return aside, nil
}

// deleteAtRestart renames path aside (Windows renames a running image but does not delete it) and deletes it when
// Windows restarts.
func deleteAtRestart(path string) error {
	aside := path + ".delete-" + fmt.Sprint(time.Now().UnixNano())
	target := path
	if windows.MoveFileEx(windows.StringToUTF16Ptr(path), windows.StringToUTF16Ptr(aside), 0) == nil {
		target = aside
	}
	return deleteWindowsFileAtRestart(windows.StringToUTF16Ptr(target))
}

// deleteWindowsFileAtRestart registers path for deletion at the next restart (tests record it instead).
var deleteWindowsFileAtRestart = func(path *uint16) error {
	return windows.MoveFileEx(path, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
}

func isReparsePoint(path string) bool {
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	return err == nil && attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
