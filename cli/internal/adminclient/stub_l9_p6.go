// Package adminclient is P4's CLI side of the admin socket. This file is a stub so P6 compiles; removed at
// integration.
package adminclient

import (
	"context"
	"errors"
)

// RequireAdmin re-runs the current command elevated (sudo / UAC) or prints the exact command (P4).
func RequireAdmin(ctx context.Context) error {
	return errors.New("this needs an administrator (escalation is P4's)")
}
