//go:build windows

package hostruntimecmd

// The elevated side of Windows operations that need an administrator. The one-service install itself runs in an
// elevated pb (P4's UAC re-run, pair_install_windows.go); the bridge keeps the uninstall.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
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
			return elevation.RunRuntimeService(ctx, executable, elevation.ActionPurge)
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

func dispatchElevatedOperation(ctx context.Context, request elevation.Request) error {
	if request.Operation == elevation.OperationRuntimeService && request.Action == elevation.ActionPurge {
		return hostinstall.Uninstall(ctx)
	}
	return errors.New("unsupported elevated Windows operation")
}
