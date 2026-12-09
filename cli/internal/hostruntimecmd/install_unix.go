//go:build darwin || linux

package hostruntimecmd

// The CLI side of the one-service install and uninstall on Linux and macOS (L9 P5). A non-root `pb install` runs
// the privileged step `sudo pb __runtime-service install` with a bounded JSON request on stdin; a root `pb install`
// runs hostinstall.InstallService in process. The step copies pb to /usr/local/bin/pb, records the login user (the
// sudo caller), writes the one unit, starts it and waits for paperboatd to report the host child ready, under the
// installer's live step (spinner + elapsed). Without a service manager (a container) only the binary is installed:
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
	"os/user"
	"runtime"
	"strconv"
	"syscall"
	"time"

	documentation "github.com/pinksaucepasta/paperboat/cli/docs"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// suppliedInstallBound is the outer bound on the privileged install step.
var suppliedInstallBound = 15 * time.Minute

// systemWorkerExecutable is the installed pb.
func systemWorkerExecutable() string { return service.PaperboatdBinary }

// InstallRunningBinary installs this executable. controlURL is the selected server (pb --server); empty uses the
// configured one.
func InstallRunningBinary(ctx context.Context, executable string, source installsource.Source, controlURL string) (string, error) {
	if err := source.Verify(executable); err != nil {
		return "", err
	}
	if NoSystemd() {
		return installBinaryOnly(ctx, executable, os.Stderr)
	}
	return installUpdateSource(ctx, executable, source, "", false, false, controlURL)
}

// InstallUpdateSource installs a supplied executable over the installation. Offline bundles are the updater's
// (TODO(l9-p7): rootupdate replaces this path).
func InstallUpdateSource(ctx context.Context, executable string, source installsource.Source, bundlePath string, force bool, controlURL string) (string, error) {
	return installUpdateSource(ctx, executable, source, bundlePath, force, true, controlURL)
}

func installUpdateSource(ctx context.Context, executable string, source installsource.Source, bundlePath string, force bool, explicitUpdate bool, controlURL string) (string, error) {
	if ctx == nil {
		return "", hostinstall.ErrInvalidRequest
	}
	if ctx.Err() != nil {
		return "", runtimeFailure("installing the supplied Paperboat executable failed; if administrator access was declined, approve it and rerun `pb install`", runtimeContextFailure(ctx))
	}
	if bundlePath != "" {
		return "", runtimeFailure("offline update bundles are applied by the Paperboat service; run `sudo pb update`", hostinstall.ErrInvalidRequest)
	}
	if explicitUpdate {
		source.Distribution = installsource.Custom
		source.AutomaticUpdates = false
	}
	if err := source.Verify(executable); err != nil {
		return "", err
	}
	server, err := installServer(controlURL)
	if err != nil {
		return "", err
	}
	installed, _ := InheritedInstallServer()
	if alreadyCurrent(ctx, source, force, bundlePath, controlURL, installed) {
		return service.PaperboatdBinary, nil // the same build runs and is healthy: nothing changes, nothing restarts
	}
	request := hostinstall.ServiceRequest{Executable: executable, ControlURL: server, Source: source}
	if err := hostinstall.ValidControlURL(server); err != nil {
		return "", runtimeFailure("the server address for this computer is not valid; pass --server https://...", err)
	}
	if os.Geteuid() != 0 {
		// The root step's file checks, before the administrator prompt, so a refusal names its fix.
		if err := hostinstall.CheckSuppliedExecutable(executable, os.Getuid()); err != nil {
			return "", err
		}
	}
	step := newPairStep(os.Stderr, "Installing the Paperboat service...")
	if os.Geteuid() == 0 {
		step.spin()
		err := installServiceAsRoot(ctx, request)
		step.end(err == nil)
		if err != nil {
			return "", runtimeFailure("installing the Paperboat service failed", err)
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

// installServer is --server, else the configured server.
func installServer(selected string) (string, error) {
	if selected != "" {
		return selected, nil
	}
	cfg, err := config.Load("")
	if err != nil {
		return "", err
	}
	return cfg.ServerURL, nil
}

// installServiceAsRoot is the root step: the one-unit install, then the manuals (best effort, as before).
func installServiceAsRoot(ctx context.Context, request hostinstall.ServiceRequest) error {
	syscall.Umask(0o022)
	if err := hostinstall.InstallService(ctx, request, nil); err != nil {
		return err
	}
	if err := documentation.Install(hostinstall.ManualDirectory); err != nil {
		fmt.Fprintln(os.Stderr, "Paperboat is installed, but its manuals could not be installed:", err)
	}
	return nil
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
	if errors.Is(err, exec.ErrWaitDelay) && stepCtx.Err() != nil {
		// sudo ended because the step was interrupted; the root step may still be running.
		return runtimeFailure("installing the Paperboat service was interrupted; the privileged step may still be finishing: run `pb status`, then `pb install` again", stepCtx.Err())
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if refused := sudoRefusal("Installing the Paperboat service", err, reason.String()); refused != nil {
			return refused
		}
		return runtimeFailure("installing the Paperboat service failed; if administrator access was declined, approve it and rerun `pb install`", err, stderrReason(reason), runtimeContextFailure(stepCtx))
	}
	return nil
}

// privilegedInstallCommand runs pb's privileged step through sudo (or directly as root) with a fixed minimal
// environment; sudo itself sets SUDO_UID/SUDO_USER, which the step resolves through the account database. A
// variable so tests can record the children it would start.
var privilegedInstallCommand = func(ctx context.Context, effectiveUID int, rootHome, _ string, executable string, arguments ...string) *exec.Cmd {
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
	if effectiveUID == 0 {
		return exec.CommandContext(ctx, "/usr/bin/env", args...)
	}
	sudo := []string{"-H", "--", "/usr/bin/env"}
	if os.Getenv("PB_RECIPE") != "" {
		// A recipe install never asks for a password: without passwordless sudo it fails at once.
		sudo = append([]string{"-n"}, sudo...)
	}
	return exec.CommandContext(ctx, "/usr/bin/sudo", append(sudo, args...)...)
}

func stderrReason(reason *tailBuffer) error {
	if text := reason.String(); text != "" {
		return errors.New("privileged step: " + text)
	}
	return nil
}

// runServiceCommand is `pb __runtime-service <op>` (root): install (request on stdin) and uninstall.
func runServiceCommand(ctx context.Context, args []string, stdin io.Reader, _, _ io.Writer) error {
	if len(args) != 1 {
		return serviceUsageError{message: "usage: __runtime-service install|uninstall"}
	}
	if os.Geteuid() != 0 {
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
		request, err := hostinstall.DecodeServiceRequest(stdin)
		if err != nil {
			return err
		}
		return installServiceAsRoot(ctx, request)
	case "uninstall":
		return hostinstall.Uninstall(ctx)
	}
	return serviceUsageError{message: "unknown service operation " + strconv.Quote(args[0])}
}

// runPurgeCommand is `pb __runtime purge` (root): the one uninstall. --preserve-cli (the old reset) is gone: reset
// is paperboatd's OpReset.
func runPurgeCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	_, err := runPurge(ctx, args, stdin, stdout, stderr)
	return err
}

func runPurge(ctx context.Context, args []string, _ io.Reader, _, _ io.Writer) ([]string, error) {
	if len(args) != 0 {
		return nil, runtimeFailure("purge does not accept arguments")
	}
	if err := hostinstall.Uninstall(ctx); err != nil {
		return nil, runtimeFailure("removing Paperboat from this computer did not finish; run `sudo pb uninstall` again", err)
	}
	return []string{service.PaperboatdServiceBinary(runtime.GOOS), statedir.Base(), statedir.RunDir()}, nil
}

// ExecutePurge runs the root uninstall for `pb uninstall` (TODO(l9-p4): pb uninstall calls OpUninstall, then this as
// root).
func ExecutePurge(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) ([]string, error) {
	if ctx == nil || stdin == nil || stdout == nil || stderr == nil {
		return nil, runtimeFailure("privileged cleanup invocation is invalid")
	}
	return runPurge(ctx, nil, stdin, stdout, stderr)
}

// ExecuteResetPurge is gone with the old reset: pb reset is paperboatd's OpReset (TODO(l9-p4): fresh_reset_other.go
// calls adminapi instead).
func ExecuteResetPurge(context.Context, io.Reader, io.Writer, io.Writer) error {
	return runtimeFailure("pb reset now goes through the Paperboat service", errors.ErrUnsupported)
}

// newUnixManualRefresher and runInstallInventoryLocked belonged to the deleted multi-unit update path.
// TODO(l9-p7): delete their caller (updated_unix.go).
func newUnixManualRefresher(string, int, int) (func(context.Context) error, error) {
	return func(context.Context) error { return documentation.Install(hostinstall.ManualDirectory) }, nil
}

func runInstallInventoryLocked(context.Context, int, bool) error { return nil }
