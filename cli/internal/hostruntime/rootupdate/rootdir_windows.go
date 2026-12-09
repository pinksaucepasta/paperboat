//go:build windows

package rootupdate

import (
	"fmt"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func platformCheckStateDir(dir string) error {
	if usermode.Enabled() {
		return nil // user mode trusts the invoking account's own files, which it could write anyway
	}
	if err := checkAdminOnly(dir); err != nil {
		return fmt.Errorf("%w: %w", errForeignStateDir, err)
	}
	return nil
}
