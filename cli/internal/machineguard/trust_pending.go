//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"fmt"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// ErrTrustPending reports that the machine guard is installed, running and ready,
// but browser HTTPS trust could not be installed in the operating system yet, for
// example because the OS denied the approval prompt or a trust tool is missing.
// Retrying the installation after approving the trust request completes it.
var ErrTrustPending = errors.New("browser HTTPS trust is pending approval")

// trustPending classifies an operating-system trust failure as pending. Context
// cancellation is never pending: it aborts the installation like any other failure.
// A reached deadline is pending: an approval prompt nobody answered (a remote Mac) must not fail the install.
func trustPending(ctx context.Context, cause error) error {
	if cause == nil {
		return nil
	}
	if err := ctx.Err(); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return reporting.WithHiddenCause(fmt.Errorf("%w: %v", ErrTrustPending, cause), cause)
}

func isTrustPending(err error) bool { return errors.Is(err, ErrTrustPending) }
