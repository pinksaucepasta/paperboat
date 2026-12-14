package windowsopenssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type SetupResult struct {
	Result
	CreatedHostKey bool
}

// Setup installs or repairs PaperboatSshd. A healthy PaperboatSshd already running this build's configuration is left
// exactly as it is (P-08): rerunning pb setup or pb install must not rewrite its files or restart it under open sessions.
func Setup(ctx context.Context, config Config) (SetupResult, error) {
	if config.ServiceName == "" {
		config.ServiceName = ServiceName
	}
	inventory, err := Inventory(ctx, config)
	if err != nil {
		return SetupResult{}, err
	}
	if err := refuseForeignService(inventory, config); err != nil {
		return SetupResult{}, err
	}
	current, err := serviceHealthyAndCurrent(ctx, config, inventory)
	if err != nil {
		return SetupResult{}, err
	}
	if current {
		if err := restoreStateCustody(ctx, config); err != nil {
			return SetupResult{}, err
		}
		return SetupResult{Result: resultForConfig(config)}, nil
	}
	var result Result
	if inventory.Class == InstallationPaperboatApproved {
		result, err = verifyInstalledResult(ctx, config)
	} else {
		result, err = Provision(ctx, config)
		// Missing, or only the Windows OpenSSH capability (System32): nothing was in Program Files and winget listed
		// no package, so the package Provision just installed is Paperboat's (G-33: runners have the capability).
		if err == nil && paperboatInstalls(inventory.Class) {
			// Best effort: the record only lets pb uninstall say it kept OpenSSH; pairing never fails on it.
			_ = writeInstallRecord(config)
		}
	}
	if err != nil {
		return SetupResult{}, err
	}
	return setupFromResult(ctx, config, result)
}

// restoreStateCustody gives a healthy PaperboatSshd's folders, key files, host keys and sshd_config their owner and DACL
// again, in place: no content changes and no restart, so P-08 holds, while a widened or deleted key file, KRL or
// host-key ACL no longer survives pb install or pb setup (a missing KRL makes sshd refuse every key). A variable for
// the unelevated tests of the healthy path.
var restoreStateCustody = func(ctx context.Context, config Config) error {
	serviceConfig, err := managedServiceConfig(config, resultForConfig(config))
	if err != nil {
		return err
	}
	if err := prepareStateDirectories(config.StateRoot, config.OwnerSID); err != nil {
		return err
	}
	if err := protectManagedKeys(ctx, config.StateRoot); err != nil {
		return err
	}
	if err := setServiceConfigSecurity(filepath.Join(config.StateRoot, "sshd_config"), config.OwnerSID); err != nil {
		return operationFailure("could not secure the managed sshd_config", ErrInstallFailed, err)
	}
	if err := protectHostKeyFiles(serviceConfig.HostKey); err != nil {
		return err
	}
	return protectHostPublicKeyFile(serviceConfig.HostKey+".pub", config.OwnerSID, config.ServiceSID)
}

// loopbackHealth reads PaperboatSshd's service and listeners; a variable for tests.
var loopbackHealth = collectLoopbackHealth

// serviceHealthyAndCurrent reports whether PaperboatSshd (already checked to be Paperboat's) runs the approved package
// healthily with the sshd_config this build writes and its host key present. Anything else is false: Setup repairs it.
// A health query that cannot be answered refuses, so nothing is written over a service whose state is unknown.
func serviceHealthyAndCurrent(ctx context.Context, config Config, inventory InstallationInventory) (bool, error) {
	service := inventory.Record.PaperboatService
	if inventory.Class != InstallationPaperboatApproved || !service.Exists || !strings.EqualFold(service.State, "running") {
		return false, nil
	}
	result := resultForConfig(config)
	healthCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	health, err := loopbackHealth(healthCtx, config, result)
	cancel()
	if err != nil {
		return false, fmt.Errorf("checking the running %s service before changing it: %w; nothing was changed. "+
			"Run `pb doctor --repair` as an administrator", config.ServiceName, err)
	}
	if ValidateLoopbackHealth(health, config, result) != nil {
		return false, nil
	}
	serviceConfig, err := managedServiceConfig(config, result)
	if err != nil {
		return false, err
	}
	path, want, err := renderServiceConfig(serviceConfig)
	if err != nil {
		return false, err
	}
	if current, err := fileHasContent(path, want); err != nil || !current {
		return false, err
	}
	if _, err := os.Lstat(serviceConfig.HostKey); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("checking the managed SSH host key: %w; run `pb doctor --repair` as an administrator", err)
	}
	return true, nil
}

// fileHasContent reports whether path holds exactly want, reading at most one byte more than want.
func fileHasContent(path string, want []byte) (bool, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the managed sshd_config: %w; run `pb doctor --repair` as an administrator", err)
	}
	defer file.Close()
	got, err := io.ReadAll(io.LimitReader(file, int64(len(want))+1))
	if err != nil {
		return false, fmt.Errorf("reading the managed sshd_config: %w; run `pb doctor --repair` as an administrator", err)
	}
	return bytes.Equal(got, want), nil
}

func setupFromResult(ctx context.Context, config Config, result Result) (SetupResult, error) {
	prepared, err := prepareStateFromResult(ctx, config, result)
	if err != nil {
		return SetupResult{}, err
	}
	return activatePreparedState(ctx, config, prepared)
}

func prepareStateFromResult(ctx context.Context, config Config, result Result) (SetupResult, error) {
	serviceConfig, err := managedServiceConfig(config, result)
	if err != nil {
		return SetupResult{}, err
	}
	if err := prepareStateDirectories(config.StateRoot, config.OwnerSID); err != nil {
		return SetupResult{}, err
	}
	if err := protectManagedKeys(ctx, config.StateRoot); err != nil {
		return SetupResult{}, err
	}
	configPath, err := WriteServiceConfig(serviceConfig)
	if err != nil {
		return SetupResult{}, err
	}
	created, err := EnsureHostKey(ctx, config)
	if err != nil {
		return SetupResult{}, err
	}
	if err := ValidateServiceConfig(config.Runner, result.SSHDPath, configPath); err != nil {
		return SetupResult{}, err
	}
	result.ConfigPath = configPath
	return SetupResult{Result: result, CreatedHostKey: created}, nil
}

// managedServiceConfig is the sshd_config this build writes for config. It fails closed before anything is written:
// without the owner there is no account to scope Paperboat's key to, and no name or global fallback.
func managedServiceConfig(config Config, result Result) (ServiceConfig, error) {
	managedUser, err := managedUserForSID(config.OwnerSID)
	if err != nil {
		return ServiceConfig{}, err
	}
	return ServiceConfig{
		StateRoot: config.StateRoot, HostKey: filepath.Join(config.StateRoot, "hostkeys", "ssh_host_ed25519_key"),
		SSHDPath: result.SSHDPath, SFTPPath: result.SFTPPath,
		AuthorizedKeys: filepath.Join(config.StateRoot, "authorized_keys", "paperboat"),
		ManagedUser:    managedUser, OwnerSID: config.OwnerSID, Port: result.Port,
	}, nil
}

// EnsureHostKey creates the managed sshd host key when its file is missing and protects the key files. Install and
// repair both call it: repair of an installation whose service still exists used to skip it, so deleted key files made
// the service unhealthy and `pb doctor --repair` fail.
func EnsureHostKey(ctx context.Context, config Config) (created bool, err error) {
	hostKey := filepath.Join(config.StateRoot, "hostkeys", "ssh_host_ed25519_key")
	if _, err := os.Lstat(hostKey); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(hostKey), 0o700); err != nil {
			return false, operationFailure("Windows could not create the managed SSH host-key directory", ErrInstallFailed, err)
		}
		keygen := filepath.Join(config.InstallRoot, "ssh-keygen.exe")
		if err := verifyBinary(ctx, config, keygen); err != nil {
			return false, err
		}
		keyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, keyErr := config.Runner.Run(keyCtx, keygen, "-q", "-t", "ed25519", "-N", "", "-f", hostKey)
		cancel()
		if keyErr != nil {
			return false, operationFailure("Windows could not create the managed SSH host key; retry setup after checking the state directory permissions", ErrInstallFailed, keyErr)
		}
		created = true
	} else if err != nil {
		return false, err
	}
	if err := protectHostKeyFiles(hostKey); err != nil {
		return false, err
	}
	return created, protectHostPublicKeyFile(hostKey+".pub", config.OwnerSID, config.ServiceSID)
}

func activatePreparedState(ctx context.Context, config Config, prepared SetupResult) (SetupResult, error) {
	result := prepared.Result
	serviceExecutable, err := paperboatServiceExecutable(config.ServiceExecutable)
	if err != nil {
		return SetupResult{}, err
	}
	if err := InstallService(ctx, config.ServiceName, serviceExecutable, result.SSHDPath, result.ConfigPath, config.OwnerSID); err != nil {
		return SetupResult{}, err
	}
	healthCtx, cancelHealth := context.WithTimeout(ctx, 15*time.Second)
	defer cancelHealth()
	if _, err := CheckLoopbackHealth(healthCtx, config, result); err != nil {
		return SetupResult{}, err
	}
	if err := RepairFirewallOwnership(ctx, config); err != nil {
		return SetupResult{}, err
	}
	return prepared, nil
}

// serviceArguments is how the managed SSH service starts pb: the installed owner is read from the protected
// runtime record, never from the command line.
func serviceArguments() []string { return []string{"daemon", "__windows-sshd-service"} }

// paperboatServiceExecutable checks the configured slot pb.exe (hostinstall.WindowsBinaryPath) is a real file.
func paperboatServiceExecutable(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", ErrInvalidConfig
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.Join(ErrServiceOwnership, err)
	}
	return filepath.Clean(path), nil
}

// paperboatInstalls reports whether Provision from this class installs the package itself: nothing was in Program Files
// and winget listed no package (missing, or only the System32 Windows capability).
func paperboatInstalls(class InstallationClass) bool {
	return class == InstallationMissing || class == InstallationWindowsCapability
}
