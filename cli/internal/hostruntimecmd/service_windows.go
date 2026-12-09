//go:build windows

package hostruntimecmd

// The elevated side of Windows operations that need an administrator. The one-service install itself runs in an
// elevated pb (P4's UAC re-run, pair_install_windows.go); the bridge keeps the remaining helper operations:
// browser HTTPS for the machine guard, PaperboatSshd setup/repair/removal and the uninstall.

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"golang.org/x/sys/windows"
)

func runServiceCommand(ctx context.Context, args []string, _ io.Reader, _, _ io.Writer) error {
	if len(args) > 0 && args[0] == elevation.BridgeCommand {
		return runServiceBridge(ctx, args[1:])
	}
	if len(args) == 1 && (args[0] == "purge" || args[0] == "uninstall") {
		if !elevation.IsCurrentProcessElevated() {
			executable, err := os.Executable()
			if err != nil {
				return err
			}
			return elevation.RunRuntimeService(ctx, executable, elevation.ActionPurge, nil)
		}
		return hostinstall.Uninstall(ctx)
	}
	return serviceUsageError{"service requires purge"}
}

func runServiceBridge(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("__runtime-service bridge", flag.ContinueOnError)
	requestPath := flags.String("request-file", "", "protected request file")
	resultPath := flags.String("result-file", "", "protected result file")
	cancelPath := flags.String("cancel-file", "", "protected cancellation marker")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *requestPath == "" || *resultPath == "" || *cancelPath == "" {
		return errors.New("service bridge requires request-file, result-file, and cancel-file")
	}
	if err := leaveRequestDirectory(); err != nil {
		return err
	}
	return elevation.Execute(ctx, *requestPath, *resultPath, *cancelPath, dispatchElevatedOperation)
}

// leaveRequestDirectory moves the elevated helper out of its request directory (ShellExecute made it the working
// directory), so a child that outlives the helper cannot keep the directory open.
func leaveRequestDirectory() error {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return fmt.Errorf("resolve the Windows system directory: %w", err)
	}
	if err := os.Chdir(system); err != nil {
		return fmt.Errorf("leave the elevation request directory: %w", err)
	}
	return nil
}

// errRemovedElevatedOperation answers bridge actions of the deleted multi-service runtime.
var errRemovedElevatedOperation = errors.New("this administrator operation belonged to the removed Windows services; Paperboat runs as one service")

func dispatchElevatedOperation(ctx context.Context, request elevation.Request) (resultErr error) {
	defer func() {
		if request.Operation == elevation.OperationOpenSSH && windowsopenssh.Unobtainable(resultErr) {
			resultErr = &elevation.RemoteError{Code: elevation.CodeOpenSSHUnobtainable, Message: "this machine cannot supply OpenSSH (neither winget nor Microsoft's installer download worked)"}
		}
	}()
	switch request.Operation {
	case elevation.OperationRuntimeService:
		switch request.Action {
		case elevation.ActionBrowserDomain:
			domainRequest, err := decodeBrowserDomain(bytes.NewReader(request.Payload))
			if err != nil {
				return err
			}
			if !strings.EqualFold(domainRequest.Owner, request.OwnerSID) {
				return errors.New("browser domain owner does not match elevation requester")
			}
			executable, err := os.Executable()
			if err != nil {
				return err
			}
			_, err = machineguard.InstallBrowserDomain(ctx, executable, domainRequest.Owner, domainRequest.Domain)
			return err
		case elevation.ActionPurge, elevation.ActionUninstall:
			return hostinstall.Uninstall(ctx)
		default:
			return errRemovedElevatedOperation
		}
	case elevation.OperationOpenSSH:
		config := windowsOpenSSHBootstrapConfig(windowsopenssh.DefaultConfig(nil), "")
		config.OwnerSID = request.OwnerSID
		switch request.Action {
		case elevation.ActionOpenSSHSetup:
			_, err := windowsopenssh.Setup(ctx, config)
			return err
		case elevation.ActionOpenSSHRepair:
			_, err := windowsopenssh.Repair(ctx, config)
			return err
		case elevation.ActionOpenSSHRemove:
			return windowsopenssh.RemovePaperboatState(ctx, config)
		}
	}
	return errors.New("unsupported elevated Windows operation")
}

// runPurgeCommand removes Paperboat from this computer: the one-service uninstall, elevated when needed.
func runPurgeCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) != 0 {
		return runtimeFailure("purge does not accept arguments")
	}
	return runServiceCommand(ctx, []string{"purge"}, stdin, stdout, stderr)
}
