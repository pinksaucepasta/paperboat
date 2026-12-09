//go:build windows

package hostruntimecmd

// `pb install` and `pb update` with a supplied executable on Windows: the one-service install
// (hostinstall.InstallService) in an elevated pb. An unelevated pb re-runs itself through UAC, as pairing does.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// windowsReadInstall is a test seam.
var windowsReadInstall = statedir.ReadInstall

// InstallRunningBinary installs this executable. controlURL is the selected server (pb --server); empty uses the
// configured one.
func InstallRunningBinary(ctx context.Context, executable string, source installsource.Source, controlURL string) (string, error) {
	return installWindows(ctx, executable, source, false, controlURL)
}

// InstallUpdateSource installs a supplied executable over the installation. Offline bundles are the updater's.
func InstallUpdateSource(ctx context.Context, executable string, source installsource.Source, bundlePath string, force bool, controlURL string) (string, error) {
	if bundlePath != "" {
		return "", runtimeFailure("offline update bundles are applied by the Paperboat service; run pb update without --bundle", hostinstall.ErrInvalidRequest)
	}
	source.Distribution = installsource.Custom
	source.AutomaticUpdates = false
	return installWindows(ctx, executable, source, force, controlURL)
}

func installWindows(ctx context.Context, executable string, source installsource.Source, force bool, controlURL string) (string, error) {
	if ctx == nil {
		return "", hostinstall.ErrInvalidRequest
	}
	if err := source.Verify(executable); err != nil {
		return "", err
	}
	installed, _ := InheritedInstallServer()
	if alreadyCurrent(ctx, source, force, "", controlURL, installed) {
		return hostinstall.WindowsBinaryPath(), nil // the same build runs and is healthy: nothing changes, nothing restarts
	}
	if !windowsProcessElevated() {
		fmt.Fprintln(os.Stderr, "Requesting administrator approval to install Paperboat")
		return "", windowsRequireAdmin(ctx) // the same command again through UAC; its exit code becomes ours
	}
	server, err := installServer(controlURL)
	if err != nil {
		return "", err
	}
	if server == "" {
		server = installed
	}
	if server == "" {
		return "", runtimeFailure("installing Paperboat needs the server address; pass --server https://...", hostinstall.ErrInvalidRequest)
	}
	account, sid, home, err := windowsInstallAccount()
	if err != nil {
		return "", err
	}
	request := hostinstall.InstallRequest{User: account, UserSID: sid, Home: home, ControlURL: strings.TrimRight(server, "/"),
		Source: executable, SourceLength: source.Length, SourceSHA256: source.SHA256}
	step := newPairStep(os.Stderr, "Installing the Paperboat service...")
	step.spin()
	err = windowsInstallService(ctx, request)
	step.end(err == nil)
	if err != nil {
		return "", runtimeFailure("installing the Paperboat service failed", err)
	}
	return hostinstall.WindowsBinaryPath(), nil
}

// windowsInstallAccount is the account that ran pb: name, SID and home. An installation made for another account
// is refused, so an administrator's install or pairing never takes over another person's Paperboat.
func windowsInstallAccount() (account, sid, home string, err error) {
	current, err := user.Current()
	if err != nil || current.Username == "" {
		return "", "", "", errors.New("could not resolve the Windows account")
	}
	if sid, err = currentBootstrapSID(); err != nil {
		return "", "", "", err
	}
	home, err = os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", "", "", runtimeFailure("could not resolve the Windows home directory", err)
	}
	if err := checkInstallAccount(sid); err != nil {
		return "", "", "", err
	}
	return current.Username, sid, home, nil
}

func checkInstallAccount(sid string) error {
	record, err := windowsReadInstall()
	if errors.Is(err, statedir.ErrNotInstalled) {
		return nil
	}
	if err != nil {
		return runtimeFailure("reading this computer's Paperboat installation failed", err)
	}
	if !strings.EqualFold(record.SID, sid) {
		return fmt.Errorf("Paperboat on this computer is installed for %s; run this as that account, or run pb uninstall first", record.LoginUser)
	}
	return nil
}

// InheritedInstallServer is the server a pb install with no --server and no build default would use: the saved
// client configuration's, else the installation's. known is false when it cannot tell.
func InheritedInstallServer() (server string, known bool) {
	cfg, err := config.Load("")
	if err != nil {
		return "", false
	}
	if strings.TrimSpace(cfg.ServerURL) != "" {
		return cfg.ServerURL, true
	}
	install, err := windowsReadInstall()
	if errors.Is(err, statedir.ErrNotInstalled) {
		return "", true
	}
	if err != nil {
		return "", false
	}
	return install.ControlURL, true
}
