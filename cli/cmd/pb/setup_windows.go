//go:build windows

package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// setupPlatformHostPrerequisites only names the managed SSH port. PaperboatSshd itself is registered by the elevated
// install (hostinstall.InstallService, after pb.exe is in Program Files); an OpenSSH step here would run before that
// and fail on every fresh machine.
func setupPlatformHostPrerequisites(context.Context) (uint16, error) {
	return windowsopenssh.DefaultConfig(nil).Port, nil
}
