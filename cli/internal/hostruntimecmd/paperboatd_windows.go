//go:build windows

package hostruntimecmd

// paperboatd on Windows (CONTRACT P6 + amendment D16): the Paperboat service (LocalSystem) runs P2's shared
// RunPaperboatd with this supervisor.Platform. Children start as the login user with the user's token (S4U when
// signed out) and CreateProcessAsUser (service.StartUserChild), with an explicit environment block. It also keeps
// what the deleted PaperboatHost service did that is still needed: keep-awake (power request + lid policy) and
// PaperboatSshd's authorized keys.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
)

// RunPaperboatdWindowsService is `pb.exe daemon` started by the service manager as the Paperboat service.
// TODO(l9-p6): daemoncmd's `pb daemon` must call this when svc.IsWindowsService() (main.go is P3's; L9 wires it).
func RunPaperboatdWindowsService() error {
	return service.RunWindowsSystemServiceWithReady(hostinstall.WindowsServiceName, func(ctx context.Context, ready func() error) error {
		platform, err := newWindowsPlatform()
		if err != nil {
			return err
		}
		if err := ready(); err != nil {
			return err
		}
		if code := RunPaperboatd(ctx, platform); code != 0 {
			return fmt.Errorf("paperboatd exited with code %d", code)
		}
		return nil
	})
}

type windowsPlatform struct {
	executable     string
	keepAwakeMu    sync.Mutex
	keepAwake      hostservice.Applier
	authorizedKeys *hostservice.WindowsAuthorizedKeys
}

var (
	_ supervisor.Platform        = (*windowsPlatform)(nil)
	_ adminapi.SSHKeysReconciler = (*windowsPlatform)(nil)
)

func newWindowsPlatform() (*windowsPlatform, error) {
	keys, err := hostservice.NewWindowsAuthorizedKeys()
	if err != nil {
		return nil, err
	}
	return &windowsPlatform{
		executable:     hostinstall.WindowsBinaryPath(),
		keepAwake:      hostservice.NewPlatformApplier(filepath.Join(statedir.RootDir(), "lid-policy.json")),
		authorizedKeys: keys,
	}, nil
}

func (p *windowsPlatform) Root() bool { return true }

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
		Stdin: enrollment, SupervisorPipe: true,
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

func ensureLogDir() error { return os.MkdirAll(filepath.Join(statedir.RootDir(), "logs"), 0o700) }

func (p *windowsPlatform) StartHost(ctx context.Context, install statedir.Install, enrollment []byte) (supervisor.HostChild, error) {
	if err := requireSID(install); err != nil {
		return nil, err
	}
	if err := ensureLogDir(); err != nil {
		return nil, err
	}
	return service.StartUserChild(windowsHostChildSpec(p.executable, install, enrollment))
}

// StartSessions starts `pb daemon __sessions` broken away from paperboatd's job; a second copy exits 3 on its own
// lock (amendment B10). paperboatd keeps no handle to it.
func (p *windowsPlatform) StartSessions(ctx context.Context, install statedir.Install) error {
	if err := requireSID(install); err != nil {
		return err
	}
	if err := ensureLogDir(); err != nil {
		return err
	}
	child, err := service.StartUserChild(windowsSessionsChildSpec(p.executable, install))
	if err != nil {
		return err
	}
	return child.Release()
}

// runAsUser runs pb.exe with args as the login user in a kill-on-close job and waits (bounded by ctx).
func (p *windowsPlatform) runAsUser(ctx context.Context, install statedir.Install, args []string, stdin []byte, capture int, log string) ([]byte, error) {
	if err := requireSID(install); err != nil {
		return nil, err
	}
	if err := ensureLogDir(); err != nil {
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

func (p *windowsPlatform) StopSessions(ctx context.Context, install statedir.Install) error {
	_, err := p.runAsUser(ctx, install, []string{"daemon", "__sessions", "--stop"}, nil, 0, "sessions-stop")
	return err
}

var windowsUserDirOps = map[string]bool{"ensure": true, "wipe": true, "machine-proof": true}

func (p *windowsPlatform) RunUserDir(ctx context.Context, install statedir.Install, op string, stdin []byte) ([]byte, error) {
	if !windowsUserDirOps[op] {
		return nil, fmt.Errorf("unknown user directory operation %q", op)
	}
	return p.runAsUser(ctx, install, []string{"daemon", "__userdir", op}, stdin, 1<<20, "userdir")
}

// ChownUserTree gives user\ to another login user (set-user only).
func (p *windowsPlatform) ChownUserTree(from statedir.Install, to statedir.Install) error {
	return hostinstall.ChangeWindowsUserTree(from, to)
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

var exitProcess = os.Exit

// Restart ends paperboatd so the service manager starts the new binary (amendment A3). The host child dies with its
// kill-on-close job; the sessions child broke away and keeps the terminals.
func (p *windowsPlatform) Restart(ctx context.Context) error {
	p.keepAwakeMu.Lock()
	closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_ = p.keepAwake.Close(closeCtx)
	cancel()
	p.keepAwakeMu.Unlock()
	exitProcess(windowsRestartExitCode)
	return nil
}

// ReconcileSSHAuthorizedKeys writes PaperboatSshd's authorized keys (a SYSTEM/Administrators-only file, as sshd
// requires) on the host child's request (adminapi.OpSSHAuthorizedKeys, proposed).
func (p *windowsPlatform) ReconcileSSHAuthorizedKeys(ctx context.Context, args adminapi.SSHAuthorizedKeysArgs) (bool, error) {
	if err := args.Validate(); err != nil {
		return false, err
	}
	return p.authorizedKeys.ReconcileAuthorizedKeys(ctx, args.Keys, args.Principal, args.Revoked)
}
