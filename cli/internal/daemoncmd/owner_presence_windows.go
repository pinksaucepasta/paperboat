//go:build windows

package daemoncmd

import (
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// installedHostdOwnerClient reaches this account's hostd over its owner-only pipe with the installation token.
func installedHostdOwnerClient(timeout time.Duration) (hostdproto.WorkerControlClient, error) {
	return installedHostdClient(timeout)
}
