//go:build windows

package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// setupPlatformHostPrerequisites only names the managed SSH port. PaperboatSshd itself is registered by the
// elevated install (hostinstall.InstallService, after pb.exe is in Program Files); a second OpenSSH step here ran
// before that and failed openssh_service_ownership_conflict on every fresh machine (P-08).
func setupPlatformHostPrerequisites(context.Context) (uint16, error) {
	return windowsopenssh.DefaultConfig(nil).Port, nil
}
