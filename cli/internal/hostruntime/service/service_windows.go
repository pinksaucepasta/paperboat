//go:build windows

package service

import (
	"context"
	"errors"

	"golang.org/x/sys/windows"
)

// WindowsRecoveryResetSeconds is how long a service must run without failing before SCM starts its
// recovery actions from the first again, so crashes spread over a day do not use up the policy.
const WindowsRecoveryResetSeconds = 60

// WindowsStopRefusalIsTransient reports a Stop refusal the stop loops retry: a service mid-transition
// answers 1061 or 1052; one that already stopped answers 1062.
func WindowsStopRefusalIsTransient(err error) bool {
	return errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) || errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) ||
		errors.Is(err, windows.ERROR_SERVICE_REQUEST_TIMEOUT) || errors.Is(err, windows.ERROR_INVALID_SERVICE_CONTROL)
}

// stopped: systemd units do not exist on Windows.
func (SystemdController) stopped(context.Context) bool { return false }
