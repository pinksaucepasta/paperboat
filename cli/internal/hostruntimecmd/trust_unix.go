//go:build !windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/cliout"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// RetryBrowserTrust re-runs only the browser HTTPS trust step as root (on a Mac it shows the certificate dialog
// again) as a live step: ok when approved, a warning when the certificate was again not approved
// (machineguard.ErrTrustPending), failed otherwise. Any sudo password is asked before the spinner starts.
func RetryBrowserTrust(ctx context.Context, stderr io.Writer) error {
	step := StartStep(ctx, stderr, "Setting up browser HTTPS...", true)
	command := sudoCommand(ctx, "--", "/usr/bin/env", "PAPERBOAT_INVOKING_UID="+strconv.Itoa(os.Getuid()), systemWorkerExecutable(), "__runtime-service", "trust")
	reason := &tailBuffer{limit: 2048}
	command.Stdout, command.Stderr = step.Writer(stderr), io.MultiWriter(step.Writer(stderr), reason)
	err := command.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == TrustPendingExitCode {
		step.s.finish(cliout.Warn)
		return machineguard.ErrTrustPending
	}
	step.End(err == nil)
	if err != nil {
		if refused := sudoRefusal("Setting up browser HTTPS", err, reason.String()); refused != nil {
			return refused
		}
		return runtimeFailure("setting up browser HTTPS failed", err, stderrReason(reason), runtimeContextFailure(ctx))
	}
	return nil
}
