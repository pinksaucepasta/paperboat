//go:build !windows

package recipeenv

import (
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

func privileged() bool { return os.Geteuid() == 0 || usermode.Enabled() }
