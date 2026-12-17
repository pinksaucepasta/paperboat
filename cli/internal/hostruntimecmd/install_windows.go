//go:build windows

package hostruntimecmd

// `pb install` (and pb login's install) on Windows: the one-service install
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
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// windowsReadInstall is a test seam.
var windowsReadInstall = statedir.ReadInstall

// InstallRunningBinary installs this executable. controlURL is the selected server (pb --server); empty uses the
// configured one.
func InstallRunningBinary(ctx context.Context, executable string, source installsource.Source, controlURL string) (string, error) {
	return installWindows(ctx, executable, source, controlURL)
}

// InstalledBinary is the pb the Paperboat service runs.
func InstalledBinary() string { return hostinstall.WindowsBinaryPath() }

func installWindows(ctx context.Context, executable string, source installsource.Source, controlURL string) (string, error) {
	if ctx == nil {
		return "", hostinstall.ErrInvalidRequest
	}
	if err := source.Verify(executable); err != nil {
		return "", err
	}
	if alreadyCurrent(ctx, source, controlURL) {
		return hostinstall.WindowsBinaryPath(), nil // the same build runs and is healthy: nothing changes, nothing restarts
	}
	if !windowsProcessElevated() {
		return "", windowsRequireAdmin(ctx) // the same command again through UAC; adminclient refuses where no prompt can appear
	}
	// --server, else the server the machine was installed with, else the configured one (its read error is the cause).
	server := controlURL
	if server == "" {
		server = recordedServer()
	}
	if server == "" {
		configured, err := installServer("")
		if err != nil {
			return "", err
		}
		server = configured
	}
	if server == "" {
		return "", runtimeFailure("installing Paperboat needs the server address; pass --server https://...", hostinstall.ErrInvalidRequest)
	}
	account, sid, home, err := windowsInstallAccount()
	if err != nil {
		return "", err
	}
	noMenuBar, chosen := menuBarChoice(ctx)
	if !chosen {
		noMenuBar = recordedNoMenuBar()
	}
	request := hostinstall.InstallRequest{User: account, UserSID: sid, Home: home, ControlURL: strings.TrimRight(server, "/"),
		SourceLength: source.Length, SourceSHA256: source.SHA256, NoMenuBar: noMenuBar}
	step := newPairStep(os.Stderr, "Installing the Paperboat service...")
	step.spin()
	err = windowsInstallService(ctx, request)
	step.end(err == nil)
	if err != nil {
		return "", installFailure("installing the Paperboat service failed", err)
	}
	return hostinstall.WindowsBinaryPath(), nil
}

// windowsSessionUser is elevation.SessionUser; a test seam.
var windowsSessionUser = elevation.SessionUser

// windowsInstallAccount is Paperboat's login user: name, SID and home of the account signed in to this Windows
// session, not the administrator whose credentials elevated pb (over the shoulder, or an elevated terminal run as
// another account on this desktop). Without a session user (session 0: an SSH logon) it is the account that ran pb.
// An installation made for another account is refused, so an install or pairing never takes over another person's
// Paperboat.
func windowsInstallAccount() (account, sid, home string, err error) {
	person, err := windowsLoginAccount()
	if err != nil || person.Username == "" {
		return "", "", "", runtimeFailure("could not resolve the Windows account signed in to this session", err)
	}
	if !filepath.IsAbs(person.HomeDir) {
		return "", "", "", runtimeFailure("could not resolve the Windows home directory of "+person.Username, nil)
	}
	if err := checkInstallAccount(person.Uid); err != nil {
		return "", "", "", err
	}
	return person.Username, person.Uid, person.HomeDir, nil
}

func windowsLoginAccount() (*user.User, error) {
	name, err := windowsSessionUser()
	if err != nil {
		return nil, err
	}
	if name == "" {
		return user.Current()
	}
	return user.Lookup(name) // Uid is the SID; HomeDir comes from the account's profile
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
		return fmt.Errorf("Paperboat on this computer is installed for %s; run this signed in to Windows as that account, or run pb uninstall first", record.LoginUser)
	}
	return nil
}

// InheritedInstallServer is the server a pb install with no --server uses: the installation's (the server the
// machine was paired with, recorded only in install.json), else the saved client configuration's (its build
// default included). known is false when it cannot tell.
func InheritedInstallServer() (server string, known bool) {
	install, recordErr := windowsReadInstall()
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

// recordedServer is the server install.json records, "" when there is none or it cannot be read.
// recordedNoMenuBar is the install's earlier --no-menu-bar, kept by installs that do not choose (pb login, pb pair).
func recordedNoMenuBar() bool {
	install, err := windowsReadInstall()
	return err == nil && install.NoMenuBar
}

func recordedServer() string {
	install, err := windowsReadInstall()
	if err != nil {
		return ""
	}
	return install.ControlURL
}
