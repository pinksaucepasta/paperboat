//go:build windows

package service

import (
	"context"
	"errors"

	"golang.org/x/sys/windows"
)

// WindowsRecoveryResetSeconds is how long a Paperboat service must run without failing before SCM starts its
// recovery actions from the first again. A day-long window made a few crashes spread over a day use up a policy
// that ends in NoAction (OpenSSH), leaving the service stopped. Prior art: tailscale
// cmd/tailscaled/install_windows.go resetPeriodSecs = 60.
const WindowsRecoveryResetSeconds = 60

// WindowsStopRefusalIsTransient reports a Stop refusal the stop loops send again on their next turn: a service
// mid-transition (start pending, controls not yet accepted) answers 1061, or 1052 ERROR_INVALID_SERVICE_CONTROL
// (GO-4J, main b5d6167920); one that already stopped answers 1062.
func WindowsStopRefusalIsTransient(err error) bool {
	return errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) || errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) ||
		errors.Is(err, windows.ERROR_SERVICE_REQUEST_TIMEOUT) || errors.Is(err, windows.ERROR_INVALID_SERVICE_CONTROL)
}

// stopped: systemd units do not exist on Windows.
func (SystemdController) stopped(context.Context) bool { return false }
