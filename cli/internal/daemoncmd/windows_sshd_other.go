//go:build !windows

package daemoncmd

import "github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"

func runWindowsSSHService() error { return windowsopenssh.ErrInstallerUnavailable }
