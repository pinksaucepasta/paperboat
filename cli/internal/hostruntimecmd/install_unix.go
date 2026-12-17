//go:build darwin || linux

package hostruntimecmd

// The CLI side of the one-service install and uninstall on Linux and macOS (L9 P5). A non-root `pb install` runs
// the privileged step `sudo pb __runtime-service install` with a bounded JSON request on stdin; a root `pb install`
// runs hostinstall.InstallService in process. The step copies pb to /usr/lib/paperboat/pb (linked from
// /usr/local/bin/pb), records the login user (the sudo caller), writes the one unit, starts it and waits for
// paperboatd to report the host child ready, under the installer's live step (spinner + elapsed). Without a service manager (a container) only the binary is installed:
// `pb daemon --foreground` is the container's main command.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	documentation "github.com/pinksaucepasta/paperboat/cli/docs"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// suppliedInstallBound is the outer bound on the privileged install step.
var suppliedInstallBound = 15 * time.Minute

// systemWorkerExecutable is the installed pb.
func systemWorkerExecutable() string { return service.PaperboatdBinary }

// InstalledBinary is the pb the Paperboat service runs.
func InstalledBinary() string { return service.PaperboatdServiceBinary(runtime.GOOS) }

// InstallRunningBinary installs this executable. controlURL is the selected server (pb --server); empty uses the
// configured one.
func InstallRunningBinary(ctx context.Context, executable string, source installsource.Source, controlURL string) (string, error) {
	if err := source.Verify(executable); err != nil {
		return "", err
	}
	if NoSystemd() {
		return installBinaryOnly(ctx, executable, os.Stderr)
	}
	return installService(ctx, executable, source, controlURL)
}

// installService installs executable as the one Paperboat service. Updates of an installed machine are paperboatd's
// (rootupdate: `pb update`, `pb update --from`); this is `pb install` only.
func installService(ctx context.Context, executable string, source installsource.Source, controlURL string) (string, error) {
	if ctx == nil {
		return "", hostinstall.ErrInvalidRequest
	}
	if ctx.Err() != nil {
		return "", runtimeFailure("installing the supplied Paperboat executable failed; if administrator access was declined, approve it and rerun `pb install`", runtimeContextFailure(ctx))
	}
	if err := source.Verify(executable); err != nil {
		return "", err
	}
	server, err := installServer(controlURL)
	if err != nil {
		return "", err
	}
	if alreadyCurrent(ctx, source, controlURL) {
		return service.PaperboatdBinary, nil // the same build runs and is healthy: nothing changes, nothing restarts
	}
	// The caller's PATH (under sudo the secure path, which the children's default covers) for the login user's terminals.
	request := hostinstall.ServiceRequest{Executable: executable, ControlURL: server, ServerSelected: controlURL != "", Source: source, Path: os.Getenv("PATH")}
	if err := hostinstall.ValidControlURL(server); err != nil {
		return "", runtimeFailure("the server address for this computer is not valid; pass --server https://...", err)
	}
	if !runningAsRoot() {
		// The root step's file checks, before the administrator prompt, so a refusal names its fix.
		if err := hostinstall.CheckSuppliedExecutable(executable, os.Getuid()); err != nil {
			return "", err
		}
	}
	step := newPairStep(os.Stderr, "Installing the Paperboat service...")
	if runningAsRoot() {
		step.spin()
		err := installServiceAsRoot(ctx, request)
		step.end(err == nil)
		if err != nil {
			return "", installFailure("installing the Paperboat service failed", err)
		}
		return service.PaperboatdBinary, nil
	}
	if !step.tty || authorizeSudoForStep(ctx) {
		step.spin()
	} else {
		step.plain()
	}
	err = runPrivilegedInstall(ctx, request, step)
	step.end(err == nil)
	if err != nil {
		return "", err
	}
	return service.PaperboatdBinary, nil
}

// installHostService and uninstallHostService are the root steps installServiceAsRoot and
// runServiceCommand dispatch to; variables so tests can record the dispatch without installing anything.
var installHostService = hostinstall.InstallService
var uninstallHostService = hostinstall.Uninstall

// installServiceAsRoot is the root step: the one-unit install, then the manuals (best effort, as before).
func installServiceAsRoot(ctx context.Context, request hostinstall.ServiceRequest) error {
	syscall.Umask(0o022)
	if err := installHostService(ctx, request, nil); err != nil {
		return err
	}
	if err := installSystemManuals(hostinstall.ManualDirectory); err != nil {
		fmt.Fprintln(os.Stderr, "Paperboat is installed, but its manuals could not be installed:", err)
	}
	askBrowserTrust(ctx)
	return nil
}

// askBrowserTrust is the install's one certificate prompt at the Mac's screen, `pb trust`'s OpTrust: paperboatd's
// guard start only checks trust (b967a9c9d5), and since the guard moved into paperboatd (a1bbd1c913) nothing in
// install asked, yet install said the certificate wasn't approved. Linux and Windows trust needs no prompt. A
// refusal or unanswered dialog leaves trust pending; install still succeeds and says how to finish (pb trust).
var askBrowserTrust = func(ctx context.Context) {
	if runtime.GOOS != "darwin" {
		return
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	guard, err := machineguard.Connect(probe, machineguard.DefaultSocket())
	var status machineguard.RuntimeStatus
	if err == nil {
		status, err = guard.Status(probe)
		guard.Close()
	}
	cancel()
	if err != nil || !status.Ready || status.TrustReady || status.DefaultBrowserDomain == "" {
		return
	}
	step := newPairStep(os.Stderr, "Approve the Paperboat certificate in the dialog on this Mac's screen (admin password)...")
	step.spin()
	_, err = adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpTrust})
	var refused *adminapi.Error
	if errors.As(err, &refused) && refused.Code == adminapi.CodeTrustPending {
		step.endPending(true) // not approved in time: the closing warning says how to finish (pb trust)
		return
	}
	step.end(err == nil)
}

// installSystemManuals writes the manuals as root only below directories no other account can change.
var installSystemManuals = func(directory string) error {
	if err := prepareSystemManualDirectory(filepath.Join(directory, "man1")); err != nil {
		return err
	}
	return documentation.Install(directory)
}

func runPrivilegedInstall(ctx context.Context, request hostinstall.ServiceRequest, step *pairStep) error {
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	stepCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), suppliedInstallBound)
	defer cancel()
	defer context.AfterFunc(ctx, func() {
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			cancel() // Ctrl-C ends it; the caller's own deadline does not cut the root step short
		}
	})()
	command := privilegedInstallCommand(stepCtx, os.Geteuid(), "", strconv.Itoa(os.Getuid()), self, "__runtime-service", "install")
	command.Stdin = bytes.NewReader(body)
	reason := &tailBuffer{limit: 2048}
	out := step.stopOnWrite(os.Stderr)
	command.Stdout, command.Stderr = out, io.MultiWriter(out, reason)
	command.WaitDelay = privilegedPipeWaitDelay
	err = command.Run()
	var killed *exec.ExitError
	if stepCtx.Err() != nil && (errors.Is(err, exec.ErrWaitDelay) || errors.As(err, &killed)) {
		// pb killed sudo at the bound or on Ctrl-C (Wait reports that kill in preference to the pipe it then gave up
		// on); a killed sudo cannot pass the kill on, so the root step may still be running.
		return StillFinishingFailure("pb stopped waiting for the Paperboat service install; the privileged step may still be finishing: run `pb status`, then `pb install` again", stepCtx.Err())
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		var status error // what the root step's exit status says, which sudo's own refusals never exit with
		switch exitStatus(err) {
		case RollbackIncompleteExitCode:
			status = service.ErrLifecycleRollbackIncomplete
		case MaintenanceBusyExitCode:
			status = installlock.ErrBusy
		}
		if status == nil {
			if refused := sudoRefusal("Installing the Paperboat service", err, reason.String()); refused != nil {
				return refused
			}
		}
		failure := installFailure("installing the Paperboat service failed; if administrator access was declined, approve it and rerun `pb install`", status, &privilegedStepError{Err: err, Output: reason.String()}, runtimeContextFailure(stepCtx)).(*CommandFailure)
		failure.step = privilegedFailedStep(reason.String()) // a --json reader sees only stdout, so the step rides in the error
		return failure
	}
	return nil
}

// privilegedFailedStep is what the privileged child said failed: its last "pb: cause:" line, else its last "pb:" line.
func privilegedFailedStep(stderr string) string {
	step, cause := "", ""
	for _, line := range strings.Split(stderr, "\n") {
		if text, ok := strings.CutPrefix(strings.TrimSpace(line), "pb: "); ok {
			step = text
			if text, ok := strings.CutPrefix(text, "cause: "); ok {
				cause = text
			}
		}
	}
	if cause != "" {
		return cause
	}
	return step
}

// privilegedInstallCommand runs pb's privileged step through sudo (or directly as root) with a fixed minimal
// environment; sudo itself sets SUDO_UID/SUDO_USER, which the step resolves through the account database. A
// variable so tests can record the children it would start.
var privilegedInstallCommand = func(ctx context.Context, effectiveUID int, rootHome, invokingUID string, executable string, arguments ...string) *exec.Cmd {
	if rootHome == "" {
		rootHome = "/root"
		if runtime.GOOS == "darwin" {
			rootHome = "/var/root"
		}
		if account, err := user.LookupId("0"); err == nil && account.HomeDir != "" {
			rootHome = account.HomeDir
		}
	}
	args := append([]string{"HOME=" + rootHome, "USER=root", "LOGNAME=root", "PATH=/usr/sbin:/usr/bin:/sbin:/bin", executable}, arguments...)
	launcher := []string{"/usr/bin/env"}
	if transient := detachedLauncher(arguments); transient != nil {
		launcher = append(transient, launcher...)
		// The transient service starts with a clean environment: carry the login user the step resolves (SUDO_UID).
		loginUID := invokingUID
		if effectiveUID == 0 {
			loginUID = os.Getenv("SUDO_UID")
		}
		if id, err := strconv.Atoi(loginUID); err == nil && id > 0 {
			args = append([]string{"SUDO_UID=" + strconv.Itoa(id)}, args...)
		}
	}
	if effectiveUID == 0 {
		return exec.CommandContext(ctx, launcher[0], append(launcher[1:], args...)...)
	}
	sudo := append([]string{"-H", "--"}, launcher...)
	if os.Getenv("PB_RECIPE") != "" {
		// A recipe install never asks for a password: without passwordless sudo it fails at once.
		sudo = append([]string{"-n"}, sudo...)
	}
	return exec.CommandContext(ctx, "/usr/bin/sudo", append(sudo, args...)...)
}

// systemdRun is the transient-unit launcher and systemdRunVersion asks its version; tests replace them.
var (
	systemdRun        = "/usr/bin/systemd-run"
	systemdRunVersion = func() string { out, _ := exec.Command(systemdRun, "--version").Output(); return string(out) }
)

// detachedLauncher runs the Linux install step as a transient systemd service (Tailscale's clientupdate does the
// same, clientupdate.go systemd-run --wait --pipe --collect). Under sudo the step is in sudo's terminal session:
// closing the terminal makes sudo-rs kill it about 3 s later even with every signal ignored (device check 11-27,
// sudo-rs 0.2.13), leaving a half install. As a service of PID 1 it finishes whatever happens to pb, sudo or the
// terminal; --wait and --pipe keep its input, output and exit status, and KillMode=process leaves what it started
// running. macOS needs none: its sudo never kills a child that ignores the hangup (runServiceCommand ignores it).
// Without a booted systemd 236+ (--collect) the step stays a plain child.
func detachedLauncher(arguments []string) []string {
	if runtime.GOOS != "linux" || len(arguments) != 2 || arguments[0] != "__runtime-service" || arguments[1] != "install" {
		return nil
	}
	if info, err := os.Stat(systemdRun); err != nil || !info.Mode().IsRegular() || !systemdBooted() {
		return nil
	}
	fields := strings.Fields(systemdRunVersion())
	if len(fields) < 2 || fields[0] != "systemd" {
		return nil
	}
	if version, err := strconv.Atoi(fields[1]); err != nil || version < 236 {
		return nil
	}
	// systemd names the unit: a fixed name would make a retry while the step still runs fail as "unit exists" instead
	// of reaching the install lock, which says another install is running.
	return []string{systemdRun, "--quiet", "--wait", "--pipe", "--collect", "--property=KillMode=process"}
}

// systemdBooted reports systemd as init (sd_booted: /run/systemd/system exists); a variable for tests.
var systemdBooted = func() bool {
	info, err := os.Stat("/run/systemd/system")
	return err == nil && info.IsDir()
}

// runServiceCommand is `pb __runtime-service <op>` (root): install (request on stdin), uninstall and browser-domain
// (pb local-access's trusted browser domain, request on stdin).
func runServiceCommand(ctx context.Context, args []string, stdin io.Reader, _, _ io.Writer) error {
	if len(args) != 1 {
		return serviceUsageError{message: "usage: __runtime-service install|uninstall|browser-domain|reload"}
	}
	if !runningAsRoot() {
		return runtimeFailure("this step needs administrator rights", hostinstall.ErrNotPrivileged)
	}
	// The root step has its own bound: it outlives the caller's sudo when the caller is interrupted.
	limit := 3 * time.Minute
	if args[0] == "install" {
		limit = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	switch args[0] {
	case "install":
		// A half-done install must not end with the terminal: Ctrl-C, a hangup or a terminate sudo relays are
		// ignored, and writes to pb's closed output return EPIPE instead of killing the step (Tailscale ignores
		// SIGPIPE the same way, tailscaled.go). Its own bound above still ends it.
		if !testing.Testing() { // tests run this step in-process: the test binary keeps its signals
			signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGPIPE)
		}
		request, err := hostinstall.DecodeServiceRequest(stdin)
		if err != nil {
			return err
		}
		return installServiceAsRoot(ctx, request)
	case "uninstall":
		return uninstallHostService(ctx)
	case "reload":
		// Started by recovery from inside paperboatd's launchd job, which the bootout ends: nothing waits for it.
		if !testing.Testing() {
			signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGPIPE)
		}
		return hostinstall.ReloadService(ctx)
	case "browser-domain":
		request, err := decodeBrowserDomain(stdin)
		if err != nil {
			return err
		}
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		syscall.Umask(0o022) // sudo keeps the caller's umask; the guard's CA and trust files need their exact modes
		_, err = machineguard.InstallBrowserDomain(ctx, executable, request.Owner, request.Domain)
		return err
	}
	return serviceUsageError{message: "unknown service operation " + strconv.Quote(args[0])}
}
