//go:build windows

package hostruntimecmd

// The CLI side of the one-service install on Windows (CONTRACT P6): an unelevated `pb install` re-runs itself
// through UAC; the elevated pb runs hostinstall.InstallService for the account that ran it, which installs
// pb.exe, the install record and the Paperboat service, starts it and waits for its host child.

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// InstallRunningBinary installs this executable. controlURL is the selected server (pb --server); empty uses the
// configured one.
func InstallRunningBinary(ctx context.Context, executable string, source installsource.Source, controlURL string) (string, error) {
	if err := source.Verify(executable); err != nil {
		return "", err
	}
	return installWindowsService(ctx, executable, controlURL)
}

// InstallUpdateSource installs a supplied executable over the installation. Offline bundles are paperboatd's.
func InstallUpdateSource(ctx context.Context, executable string, source installsource.Source, bundlePath string, _ bool, controlURL string) (string, error) {
	if bundlePath != "" {
		return "", runtimeFailure("offline update bundles are applied by the Paperboat service; run `pb update --from` as an administrator", hostinstall.ErrInvalidRequest)
	}
	source.Distribution = installsource.Custom
	source.AutomaticUpdates = false
	if err := source.Verify(executable); err != nil {
		return "", err
	}
	return installWindowsService(ctx, executable, controlURL)
}

func installWindowsService(ctx context.Context, executable, controlURL string) (string, error) {
	server, err := installServer(controlURL)
	if err != nil {
		return "", err
	}
	if server == "" {
		return "", runtimeFailure("this computer has no Paperboat server address; pass --server https://...", hostinstall.ErrInvalidRequest)
	}
	if !windowsProcessElevated() {
		// The same command again through a UAC prompt; its exit code becomes ours (adminclient.RerunExit).
		return "", windowsRequireAdmin(ctx)
	}
	account, sid, home, err := windowsLoginAccount()
	if err != nil {
		return "", err
	}
	request := hostinstall.InstallRequest{User: account, UserSID: sid, Home: home, ControlURL: strings.TrimRight(server, "/"), Source: executable}
	step := newPairStep(os.Stderr, "Installing the Paperboat service...")
	step.spin()
	err = windowsInstallService(ctx, request)
	step.end(err == nil)
	if err != nil {
		return "", runtimeFailure("installing the Paperboat service failed", err)
	}
	return hostinstall.WindowsBinaryPath(), nil
}

// installServer is --server, else the configured server.
func installServer(selected string) (string, error) {
	if selected != "" {
		return selected, nil
	}
	cfg, err := config.Load("")
	if err != nil {
		return "", err
	}
	return cfg.ServerURL, nil
}

// InheritedInstallServer is the server a pb install with no --server and no build default would use: the saved
// client configuration's, else the install record's. known is false when it cannot tell.
func InheritedInstallServer() (server string, known bool) {
	cfg, err := config.Load("")
	if err != nil {
		return "", false
	}
	if strings.TrimSpace(cfg.ServerURL) != "" {
		return cfg.ServerURL, true
	}
	install, err := statedir.ReadInstall()
	if err == nil {
		return install.ControlURL, true
	}
	return "", errors.Is(err, statedir.ErrNotInstalled)
}
