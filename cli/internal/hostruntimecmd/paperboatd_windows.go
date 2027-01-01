//go:build windows

package hostruntimecmd

// paperboatd on Windows: the Paperboat service (LocalSystem) runs RunPaperboatd with this supervisor.Platform.
// Children start as the login user with the user's token (S4U when signed out) and CreateProcessAsUser
// (service.StartUserChild), with an explicit environment block. It also provides keep-awake (power request + lid
// policy) and PaperboatSshd's authorized keys.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// RunPaperboatdWindowsService is `pb.exe daemon` started by the service manager as the Paperboat service: the
// shared RunPaperboatd with the Windows platform. The service reports running once the admin pipe listens
// (listenAdmin), so a paperboatd that fails before that is a failed start, not a started-then-stopped service.
// daemoncmd's `pb daemon` calls it when the service manager started it (paperboatd_command_windows.go).
func RunPaperboatdWindowsService() error {
	return service.RunWindowsSystemServiceWithReady(hostinstall.WindowsServiceName, func(ctx context.Context, ready func() error) error {
		platform, err := newWindowsPlatform()
		if err != nil {
			return err
		}
		defer platform.closeLog()
		windowsServiceReady.Store(&ready)
		defer windowsServiceReady.Store(nil)
		if code := RunPaperboatd(ctx, platform); code != 0 {
			return fmt.Errorf("paperboatd exited with code %d", code)
		}
		return nil
	})
}

// windowsServiceReady is the service manager's ready callback while the service runs.
var windowsServiceReady atomic.Pointer[func() error]

// listenAdmin is paperboatd's admin pipe (adminapi's ListenPipe); the service reports running right after it listens.
func listenAdmin() (net.Listener, error) {
	listener, err := adminapi.ListenPipe()
	if ready := windowsServiceReady.Load(); ready != nil {
		err = errors.Join(err, (*ready)())
	}
	return listener, err
}

// The platformHooks of RunPaperboatd: the installer wrote the record, the enrollment and the state ACLs.
func (p *windowsPlatform) prepareRootSide() error                 { return nil }
func (p *windowsPlatform) discardFirstStart()                     {} // the installer prepared everything
func (p *windowsPlatform) readInstall() (statedir.Install, error) { return statedir.ReadInstall() }
func (p *windowsPlatform) output() (io.Writer, io.Writer)         { return p.log, p.log }

func (p *windowsPlatform) checkStart(statedir.Install) error { return nil } // the installer prepared everything

// started hands the installer's enrollment (root\enrollment.json) to the host child; it stays on disk until a
// host child confirms it (enrollmentConfirmed).
func (p *windowsPlatform) started(_ context.Context, _ statedir.Install) []byte {
	enrollment, err := hostinstall.ReadWindowsEnrollment()
	if err != nil {
		fmt.Fprintln(p.log, "paperboatd: the enrollment handed over by the installer is unusable:", err)
	}
	return enrollment
}

func (p *windowsPlatform) enrollmentConfirmed() {
	if err := hostinstall.RemoveWindowsEnrollment(); err != nil {
		fmt.Fprintln(p.log, "paperboatd: removing the used enrollment failed:", err)
	}
}

func (p *windowsPlatform) containerMode() bool { return false }

// RunPaperboatd finds the hooks by a type assertion: a signature drift would silently drop the enrollment.
var _ platformHooks = (*windowsPlatform)(nil)

// openPaperboatdLog is root\logs\paperboatd.log, cut when it passes 4 MiB. It is opened before PrepareDirs, so it
// is used only when root\logs already is a plain directory SYSTEM or Administrators own (the installer made it).
func openPaperboatdLog() (io.Writer, func()) {
	if hostinstall.CheckWindowsRootDir(filepath.Join(statedir.RootDir(), "logs")) != nil {
		return io.Discard, func() {}
	}
	path := windowsChildLog("paperboatd")
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() > 4<<20 {
		_ = os.Truncate(path, 0)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return io.Discard, func() {}
	}
	return file, func() { _ = file.Close() }
}

// accountRecord is the install record for another login user (set-user): the account's SID and profile.
func accountRecord(name string, current statedir.Install) (statedir.Install, error) {
	next, err := lookupWindowsUser(name)
	if err != nil {
		return statedir.Install{}, err
	}
	current.LoginUser, current.UID, current.GID, current.SID, current.Home = next.LoginUser, -1, -1, next.SID, next.Home
	return current, nil
}

// There is no foreground (container) supervisor on Windows.
func foregroundSupervisorSeen() bool { return false }

// lookupWindowsUser resolves a local or domain account to its SID and profile directory.
func lookupWindowsUser(name string) (statedir.Install, error) {
	if name == "" || len(name) > 256 || strings.ContainsAny(name, "\x00\r\n") {
		return statedir.Install{}, errors.New("name a Windows account")
	}
	sid, _, accountType, err := windows.LookupSID("", name)
	if err != nil {
		return statedir.Install{}, fmt.Errorf("no Windows account named %s", name)
	}
	if accountType != windows.SidTypeUser {
		return statedir.Install{}, fmt.Errorf("%s is not a user account", name)
	}
	account, domain, _, err := sid.LookupAccount("")
	if err != nil {
		return statedir.Install{}, err
	}
	home, err := windowsProfilePath(sid.String())
	if err != nil {
		return statedir.Install{}, fmt.Errorf("%s has no profile on this computer yet; sign in to it once, then try again", name)
	}
	login := account
	if domain != "" {
		login = domain + `\` + account
	}
	return statedir.Install{LoginUser: login, UID: -1, GID: -1, SID: sid.String(), Home: home}, nil
}

func windowsProfilePath(sid string) (string, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\`+sid, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer key.Close()
	value, _, err := key.GetStringValue("ProfileImagePath")
	if err != nil {
		return "", err
	}
	expanded, err := registry.ExpandString(value)
	if err != nil || !filepath.IsAbs(expanded) {
		return "", errors.New("invalid profile path")
	}
	return filepath.Clean(expanded), nil
}

type windowsPlatform struct {
	executable     string
	log            io.Writer
	closeLog       func()
	keepAwakeMu    sync.Mutex
	keepAwake      hostservice.Applier
	authorizedKeys *hostservice.WindowsAuthorizedKeys
}

var (
	_ supervisor.Platform = (*windowsPlatform)(nil)
	_ supervisor.SSHKeys  = (*windowsPlatform)(nil)
)

func newWindowsPlatform() (*windowsPlatform, error) {
	keys, err := hostservice.NewWindowsAuthorizedKeys()
	if err != nil {
		return nil, err
	}
	log, closeLog := openPaperboatdLog()
	return &windowsPlatform{
		executable:     hostinstall.WindowsBinaryPath(),
		log:            log,
		closeLog:       closeLog,
		keepAwake:      hostservice.NewPlatformApplier(filepath.Join(statedir.RootDir(), "lid-policy.json")),
		authorizedKeys: keys,
	}, nil
}

// Root: paperboatd runs as LocalSystem; anything else (a user running `pb daemon` by hand) gets no root operations.
func (p *windowsPlatform) Root() bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && user.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
}

// PrepareDirs creates Base, root\, run\ and user\ and sets their DACLs by handle (nothing inside user\ is opened).
func (p *windowsPlatform) PrepareDirs(install statedir.Install) error {
	return hostinstall.PrepareWindowsStateDirs(install)
}

func windowsChildEnvironment(install statedir.Install) map[string]string {
	environment := map[string]string{"PAPERBOAT_LOGIN_USER": install.LoginUser}
	if install.ControlURL != "" {
		environment["PAPERBOAT_CONTROL_URL"] = install.ControlURL
	}
	return environment
}

// windowsChildLog is a SYSTEM-only log under root\logs (never a path in user\: paperboatd must not open those).
func windowsChildLog(name string) string {
	return filepath.Join(statedir.RootDir(), "logs", name+".log")
}

func windowsHostChildSpec(executable string, install statedir.Install, enrollment []byte) service.UserChildSpec {
	return service.UserChildSpec{
		Executable: executable, Arguments: []string{"daemon", "__host"}, UserSID: install.SID,
		Environment: windowsChildEnvironment(install), LogPath: windowsChildLog("host"),
		Stdin: enrollment, SupervisorPipe: true, OwnJob: true, // outlives a restart to hand over
	}
}

func windowsSessionsChildSpec(executable string, install statedir.Install) service.UserChildSpec {
	return service.UserChildSpec{
		Executable: executable, Arguments: []string{"daemon", "__sessions"}, UserSID: install.SID,
		Environment: windowsChildEnvironment(install), LogPath: windowsChildLog("sessions"),
		Breakaway: true,
	}
}

func requireSID(install statedir.Install) error {
	if install.SID == "" {
		return errors.New("the install record names no Windows account SID")
	}
	return nil
}

func (p *windowsPlatform) StartHost(ctx context.Context, install statedir.Install, enrollment []byte) (supervisor.HostChild, error) {
	if err := requireSID(install); err != nil {
		return nil, err
	}
	return service.StartUserChild(windowsHostChildSpec(p.executable, install, enrollment))
}

// StartSessions starts `pb daemon __sessions` broken away from paperboatd's job; a second copy exits 3 on its own
// lock. paperboatd keeps no handle to it.
func (p *windowsPlatform) StartSessions(ctx context.Context, install statedir.Install) error {
	if err := requireSID(install); err != nil {
		return err
	}
	child, err := service.StartUserChild(windowsSessionsChildSpec(p.executable, install))
	if err != nil {
		if child != nil {
			_ = child.Release()
		}
		return err
	}
	return child.Release()
}

// runAsUser runs pb.exe with args as the login user in a kill-on-close job and waits (bounded by ctx).
func (p *windowsPlatform) runAsUser(ctx context.Context, install statedir.Install, args []string, stdin []byte, capture int, log string) ([]byte, error) {
	if err := requireSID(install); err != nil {
		return nil, err
	}
	if stdin == nil {
		stdin = []byte{}
	}
	child, err := service.StartUserChild(service.UserChildSpec{
		Executable: p.executable, Arguments: args, UserSID: install.SID, Environment: windowsChildEnvironment(install),
		LogPath: windowsChildLog(log), Stdin: stdin, CaptureStdout: capture,
	})
	if err != nil {
		return nil, err
	}
	select {
	case <-child.Done():
	case <-ctx.Done():
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		return nil, errors.Join(ctx.Err(), child.Stop(stopCtx))
	}
	output, outputErr := child.Output()
	code := child.ExitCode()
	stopErr := child.Stop(context.Background())
	if code != 0 {
		return output, errors.Join(fmt.Errorf("pb %s exited with code %d", strings.Join(args, " "), code), stopErr)
	}
	return output, errors.Join(outputErr, stopErr)
}

// RepairManagedSSH restores PaperboatSshd for the recorded login user (windowsopenssh.Repair: Paperboat's own
// service, config and keys only; a foreign PaperboatSshd is refused).
func (p *windowsPlatform) RepairManagedSSH(ctx context.Context, install statedir.Install) error {
	if err := requireSID(install); err != nil {
		return err
	}
	return hostinstall.RepairWindowsSSHD(ctx, install.SID)
}

func (p *windowsPlatform) StopSessions(ctx context.Context, install statedir.Install) error {
	if err := requireSID(install); err != nil {
		return err
	}
	// The login user's stop may be refused (a UAC-filtered token, a process started with the full one), so the
	// service ends what is left and its answer is the result.
	if _, err := userDirChild(p, ctx, install, []string{"daemon", "__sessions", "--stop"}, nil, 0, "sessions-stop"); err != nil {
		fmt.Fprintln(p.log, "paperboatd: the login user could not end every sessions process:", err)
	}
	return stopSessionsOf(ctx, p.executable, install.SID)
}

var windowsUserDirOps = map[string]bool{"ensure": true, "wipe": true, "machine-proof": true}

func (p *windowsPlatform) RunUserDir(ctx context.Context, install statedir.Install, op string, stdin []byte) ([]byte, error) {
	if !windowsUserDirOps[op] {
		return nil, fmt.Errorf("unknown user directory operation %q", op)
	}
	ctx, cancel := context.WithTimeout(ctx, userDirLimit)
	defer cancel()
	return userDirChild(p, ctx, install, []string{"daemon", "__userdir", op}, stdin, 1<<20, "userdir")
}

// userDirChild is runAsUser; a test replaces it with a child that hangs.
var userDirChild = (*windowsPlatform).runAsUser

// ParkUserDir moves the old login user's user\ to root\parked\user in one rename (set-user only).
func (p *windowsPlatform) ParkUserDir() error {
	return hostinstall.ParkWindowsUserDir()
}

// RestoreUserDir puts the parked user\ back when set-user could not record the new account.
func (p *windowsPlatform) RestoreUserDir() error {
	return hostinstall.RestoreWindowsUserDir()
}

func (p *windowsPlatform) KeepAwake(ctx context.Context, on bool) error {
	p.keepAwakeMu.Lock()
	defer p.keepAwakeMu.Unlock()
	mode := hostservice.AllowSleep
	if on {
		mode = hostservice.KeepAwake
	}
	return p.keepAwake.Apply(ctx, mode)
}

// windowsRestartExitCode: paperboatd exits without reporting SERVICE_STOPPED, so the service manager runs the
// recovery action (restart) the installer registered.
const windowsRestartExitCode = 3

var (
	exitProcess = os.Exit
	restartSSHD = hostinstall.RestartWindowsSSHD
)

// Restart ends paperboatd so the service manager starts the new binary. The host child, told to retire
// (restartSerialized), holds its own job and hands over to the next one's; the sessions child keeps the terminals.
// PaperboatSshd's service process runs pb.exe too: it is started again first, on the binary now installed (an
// update's, or a rollback's).
func (p *windowsPlatform) Restart(ctx context.Context) error {
	sshdCtx, cancelSSHD := context.WithTimeout(ctx, 70*time.Second)
	if err := restartSSHD(sshdCtx); err != nil {
		fmt.Fprintln(p.log, "paperboatd: restarting PaperboatSshd on the installed pb.exe failed:", err)
	}
	cancelSSHD()
	p.keepAwakeMu.Lock()
	closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_ = p.keepAwake.Close(closeCtx)
	cancel()
	p.keepAwakeMu.Unlock()
	exitProcess(windowsRestartExitCode)
	return nil
}

// ReconcileSSHAuthorizedKeys replaces PaperboatSshd's authorized keys and revocation list (SYSTEM/Administrators-only
// files, as sshd requires) with a CA set paperboatd verified (paperboatd_sshkeys.go; supervisor.SSHKeys).
func (p *windowsPlatform) ReconcileSSHAuthorizedKeys(ctx context.Context, keys []string, principal string, revoked []string) (bool, error) {
	return p.authorizedKeys.ReconcileAuthorizedKeys(ctx, keys, principal, revoked)
}
