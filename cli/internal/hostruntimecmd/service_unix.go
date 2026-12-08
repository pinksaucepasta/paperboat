//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

func runServiceCommand(ctx context.Context, args []string, stdin io.Reader, stdout, _ io.Writer) error {
	// Privileged service operations create shared directories with explicit
	// modes. sudo preserves the caller's umask, so fix it for this process to
	// make installed parents independent of whoever invoked the operation.
	if os.Geteuid() == 0 {
		syscall.Umask(0o022)
	}
	if len(args) == 1 && args[0] == "browser-domain" {
		if os.Geteuid() != 0 {
			return hostinstall.ErrNotPrivileged
		}
		request, err := decodeBrowserDomain(stdin)
		if err != nil {
			return err
		}
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		_, err = machineguard.InstallBrowserDomain(ctx, executable, request.Owner, request.Domain)
		return err
	}
	if len(args) == 1 && args[0] == "trust" {
		// pb trust: only the browser HTTPS trust step. The guard installer re-runs it (repairing the guard if
		// needed, as InstallBrowserDomain does); a certificate that was not approved stays pending.
		if os.Geteuid() != 0 {
			return hostinstall.ErrNotPrivileged
		}
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		undo, err := machineguard.Install(ctx, executable, "", nil)
		if undo != nil {
			undo.Discard()
		}
		return err
	}
	if len(args) >= 1 && args[0] == "inventory" {
		if os.Geteuid() != 0 {
			return hostinstall.ErrNotPrivileged
		}
		if len(args) > 2 || len(args) == 2 && args[1] != "--check" {
			return serviceUsageError{"inventory accepts only --check"}
		}
		return writePurgeResult(ctx, stdout, runInstallInventory(ctx, operatorServiceUID(), len(args) == 2))
	}
	if len(args) == 1 && args[0] == "render-candidate" {
		// A signed update's helper (the previous build) installs this build's own render of its units.
		request, err := hostinstall.Decode(stdin)
		if err != nil {
			return err
		}
		rendered, err := hostinstall.RenderCandidate(request)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(rendered)
	}
	if len(args) >= 1 && args[0] == "stage-candidate" {
		// A signed update's helper (the previous build) has this build stage its own services.
		if os.Geteuid() != 0 {
			return hostinstall.ErrNotPrivileged
		}
		if len(args) > 2 || len(args) == 2 && args[1] != "--session-owner-only" {
			return errors.New("stage-candidate accepts only --session-owner-only")
		}
		request, err := hostinstall.Decode(stdin)
		if err != nil {
			return err
		}
		staged, err := hostinstall.StageCandidate(ctx, request, len(args) == 1)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(staged)
	}
	preserveCLI := len(args) == 2 && args[0] == "purge" && args[1] == "--preserve-cli"
	if (!preserveCLI && len(args) != 1) || args[0] != "install" && args[0] != "commit" && args[0] != "repair" && args[0] != "repair-persisted" && args[0] != "stop" && args[0] != "uninstall" && args[0] != "uninstall-persisted" && args[0] != "purge" && args[0] != "install-supplied" && args[0] != "commit-supplied" && args[0] != "rollback-supplied" {
		return serviceUsageError{"service requires install, commit, repair, repair-persisted, stop, uninstall, purge or inventory"}
	}
	if args[0] == "uninstall" && os.Geteuid() != 0 {
		if _, err := os.Stat(systemWorkerExecutable()); runtimeCausesOnly(err, os.ErrNotExist) {
			if err := machineguard.CleanupUserTrust(ctx); err != nil {
				return err
			}
			return removeSystemWorkerCommand()
		} else if err != nil {
			return err
		}
		if err := authorizePersistedUninstall(ctx); err != nil {
			return err
		}
		if err := machineguard.CleanupUserTrust(ctx); err != nil {
			return fmt.Errorf("remove browser certificate trust: %w", err)
		}
		return removeSystemWorkerCommand()
	}
	if os.Geteuid() != 0 {
		return hostinstall.ErrNotPrivileged
	}
	if args[0] == "uninstall-persisted" {
		return hostinstall.UninstallPersisted(ctx)
	}
	if args[0] == "repair-persisted" {
		return withInstallInventory(ctx, withOperatorServices(ctx, hostinstall.RepairPersisted(ctx)))
	}
	if args[0] == "purge" {
		removed, warnings, err := purgeSystemInstallationReport(ctx, preserveCLI)
		return writePurgeReport(ctx, stdout, err, removed, warnings)
	}
	request, err := hostinstall.Decode(stdin)
	if err != nil {
		return err
	}
	if args[0] == "install-supplied" || args[0] == "commit-supplied" || args[0] == "rollback-supplied" {
		// A half-done install or rollback must not end with the terminal: Ctrl-C, a hangup or a terminate sudo relays
		// from it are ignored, and writes to pb's closed output return EPIPE instead of killing the step (device check
		// 11-27: a resumed rollback died of SIGPIPE writing its error). Tailscale ignores SIGPIPE the same way
		// (tailscaled.go:623).
		signal.Ignore(syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGPIPE)
		var recover func(context.Context) error
		hooks := hostinstall.PreparedUpdateHooks{}
		if args[0] == "install-supplied" {
			// Bound to the request the installation runs with: an offline bundle's version is known only
			// once the helper has verified the bundle.
			hooks.Bind = func(resolved hostinstall.Request) (drain func(context.Context), stage, validate func(context.Context) error) {
				drain, stage, validate, recover = suppliedUpdateValidator(ctx, resolved)
				return drain, stage, validate
			}
		}
		err := hostinstall.SuppliedBinary(ctx, request, args[0], hooks)
		if err != nil && recover != nil {
			err = errors.Join(err, recover(context.WithoutCancel(ctx)))
		}
		if err == nil && args[0] == "install-supplied" {
			err = ensureSystemCommandLink(systemCommandDirectory)
		}
		if err == nil && args[0] != "commit-supplied" {
			// The daemon restarts on the supplied (or, on rollback, the restored) binary.
			err = hostinstall.InstallSuppliedOperatorServices(ctx, request, args[0], operatorCallerUID())
		}
		return err
	}
	if args[0] == "uninstall" {
		return hostinstall.Uninstall(ctx, request)
	}
	if args[0] == "commit" {
		return withInstallInventory(ctx, withOperatorServices(ctx, hostinstall.Commit(ctx, request)))
	}
	if args[0] == "repair" {
		return withInstallInventory(ctx, withOperatorServices(ctx, hostinstall.Repair(ctx, request)))
	}
	if args[0] == "stop" {
		return hostinstall.Stop(ctx, request)
	}
	// A successful install is finished by commit; a failed one ends here.
	if err := hostinstall.Install(ctx, request); err != nil {
		return withInstallInventory(ctx, err)
	}
	// Pairing runs as the account, which cannot write the system command directory: this step makes the command.
	return ensureSystemCommandLink(systemCommandDirectory)
}

// withOperatorServices writes the local daemon and config sync units for the recorded operator once the
// root step that writes hostd and the updater has succeeded.
func withOperatorServices(ctx context.Context, err error) error {
	if err != nil {
		return err
	}
	return installOperatorServices(ctx, operatorCallerUID())
}

var installOperatorServices = hostinstall.InstallOperatorServices

// operatorCallerUID is the uid the sudo helper named, or -1 when root ran the step directly.
func operatorCallerUID() int {
	if os.Getenv("PAPERBOAT_INVOKING_UID") == "" {
		return -1
	}
	return invokingServiceUID()
}

// withInstallInventory ends a root install operation, failed or not, with the
// install inventory; the operation's own failure stays first.
func withInstallInventory(ctx context.Context, err error) error {
	return errors.Join(err, runInstallInventory(context.WithoutCancel(ctx), operatorServiceUID(), false))
}

func authorizePersistedUninstall(ctx context.Context) error {
	executable := systemWorkerExecutable()
	command := sudoCommand(ctx, "--", "/usr/bin/env",
		"PAPERBOAT_INVOKING_UID="+strconv.Itoa(os.Getuid()), executable, "__runtime-service", "uninstall-persisted")
	reason := &tailBuffer{limit: 2048}
	command.Stderr = reason
	if err := command.Run(); err != nil {
		if refused := sudoRefusal("Removing the Paperboat system service", err, reason.String()); refused != nil {
			return refused
		}
		return runtimeFailure("administrator approval or service removal failed", err, runtimeContextFailure(ctx))
	}
	return nil
}

func systemWorkerExecutable() string {
	layout, _ := service.DefaultLayout(runtime.GOOS)
	return layout.Binary
}

// installedOperatorUID reads the installation record; a variable so tests can stand in for it.
var installedOperatorUID = hostinstall.InstalledOperatorUID

// operatorServiceUID is the account the installed runtime runs as. With no readable record (a half install) the
// invoking account is the one that was installing.
func operatorServiceUID() int {
	if uid, err := installedOperatorUID(); err == nil {
		return uid
	}
	return invokingServiceUID()
}

func invokingServiceUID() int {
	uid, _ := machineguard.InvokingUID()
	return uid
}

func removeSystemWorkerCommand() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	commandPath := filepath.Join(home, ".local", "bin", "pb")
	info, err := os.Lstat(commandPath)
	if runtimeCausesOnly(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	target, err := os.Readlink(commandPath)
	if err != nil {
		return err
	}
	if target != systemWorkerExecutable() {
		return nil
	}
	return os.Remove(commandPath)
}

// ensureSystemCommandLink makes directory/pb the link to the machine's one installed binary. It runs as root in the
// privileged install step, because a non-root `pb install` cannot write the system command directory.
func ensureSystemCommandLink(directory string) error {
	layout, err := service.DefaultLayout(runtime.GOOS)
	if err != nil {
		return err
	}
	if target, err := os.Readlink(filepath.Join(directory, "pb")); err == nil && target == layout.Binary {
		return nil
	}
	link, err := installWorkerCommand(directory, layout.Binary)
	if err != nil {
		return err
	}
	return link.Commit()
}
