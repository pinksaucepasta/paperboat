//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// InheritedInstallServer is the server a pb install with no --server uses: the installation's (the server the
// machine was paired with, recorded only in root's install.json), else the saved client configuration's (its build
// default included). It reads only; known is false when it cannot tell, so a caller refuses only a definite "no
// server". An unprivileged caller cannot read install.json: the privileged install step keeps the recorded server
// then (hostinstall.ServiceRequest.ServerSelected).
func InheritedInstallServer() (server string, known bool) {
	install, recordErr := statedir.ReadInstall()
	if recordErr == nil && install.ControlURL != "" {
		return install.ControlURL, true
	}
	cfg, err := config.Load("")
	if err != nil {
		return "", false
	}
	if strings.TrimSpace(cfg.ServerURL) != "" {
		return cfg.ServerURL, true
	}
	if errors.Is(recordErr, statedir.ErrNotInstalled) {
		return "", true
	}
	return "", false
}

// recordedServer is the server install.json records, "" when there is none or this process cannot read it.
func recordedServer() string {
	install, err := statedir.ReadInstall()
	if err != nil {
		return ""
	}
	return install.ControlURL
}
