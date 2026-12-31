//go:build windows

package runtime

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/availability"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func initializeProductionManagedSSH(ctx context.Context, host *managedssh.Host, controlURL string, transport http.RoundTripper, registration runtimeidentity.Registration, identity managedSSHIdentitySource, caSets *managedSSHCASets, generation, workerEpoch uint64, keyEvents *machineevents.Subscription) (Service, error) {
	if registration.MachineID == "" || registration.InstallationGeneration < 1 || identity == nil {
		return nil, errors.Join(ErrManagedSSHUnavailable, errors.New("Windows managed SSH registration is incomplete"))
	}
	if registration.SSHPort == 0 && registration.SSHUser == "" {
		return nil, nil
	}
	if registration.SSHPort == 0 || registration.SSHUser == "" {
		return nil, ErrManagedSSHUnavailable
	}
	targetEpoch, port := uint64(registration.InstallationGeneration), registration.SSHPort
	if workerEpoch != 0 {
		targetEpoch = workerEpoch // as on Unix (production_unix.go)
	}
	// One PaperboatSshd (no per-release generations): the registered port is the target.
	var err error
	// PaperboatSshd is an SCM-managed service and can still be binding its
	// loopback sockets while the owner-scoped host supervisor starts. A single
	// probe here turns that normal startup race into a permanent stopped hostd.
	// Retry only within a bounded startup window; genuine failures still fail
	// closed and are reported to the control plane.
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		_, err = host.ReconcileTarget(probeCtx, targetEpoch, port)
		if err == nil || !errors.Is(err, managedssh.ErrSSHTargetUnavailable) {
			break
		}
		retry := time.NewTimer(250 * time.Millisecond)
		select {
		case <-probeCtx.Done():
			retry.Stop()
		case <-retry.C:
		}
		if probeCtx.Err() != nil {
			err = errors.Join(managedssh.ErrSSHTargetUnavailable, probeCtx.Err())
			break
		}
	}
	if errors.Is(err, managedssh.ErrSSHTargetUnavailable) {
		return nil, errors.Join(ErrManagedSSHUnavailable, errors.New("PaperboatSshd loopback target is unavailable"), err)
	}
	if err != nil {
		return nil, err
	}
	sshStateRoot := filepath.Join(statedir.Base(), "ssh")
	hostKeyDir := filepath.Join(sshStateRoot, "hostkeys")
	// Re-read on every change: pb doctor --repair recreates deleted host keys while hostd keeps running, and the
	// server must learn the new key (Unix does the same with its /etc/ssh watch).
	readPublicKeys := windowsHostPublicKeys(hostKeyDir)
	publicKeys, err := readPublicKeys()
	if err != nil {
		return nil, errors.Join(ErrManagedSSHUnavailable, errors.New("read Windows Paperboat host keys"), err)
	}
	if len(publicKeys) == 0 || generation == 0 {
		return nil, errors.Join(ErrManagedSSHUnavailable, errors.New("Windows Paperboat host-key inventory is empty"))
	}
	watchHostKeys := func(ctx context.Context) (<-chan struct{}, error) {
		return watchHostKeyFiles(ctx, hostKeyDir, sshHostKeyQuiet)
	}
	client := api.New(controlURL, config.Credential{}, &http.Client{Transport: transport, Timeout: 15 * time.Second})
	return &managedSSHKeyReconciler{host: host, client: client, caSets: caSets, identity: identity, registration: registration, workerGeneration: generation, publicKeys: publicKeys, readPublicKeys: readPublicKeys, watchHostKeys: watchHostKeys, home: sshStateRoot, interval: 30 * time.Second, timeout: 10 * time.Second, events: keyEvents}, nil
}

// windowsHostPublicKeys reads the managed sshd's host public key from dir, at every call.
func windowsHostPublicKeys(dir string) func() ([]string, error) {
	return func() ([]string, error) {
		inventory, err := managedssh.ReadHostPublicKeys([]string{filepath.Join(dir, "ssh_host_ed25519_key.pub")}, 0)
		if err != nil {
			return nil, err
		}
		publicKeys := make([]string, len(inventory.Keys))
		for i := range inventory.Keys {
			publicKeys[i] = inventory.Keys[i].PublicKey
		}
		return publicKeys, nil
	}
}

// interactiveShell is the shell of a new terminal (not of pb exec, recipes or ssh): PowerShell 7 installed for the
// machine, in its usual folder or one of installed, else Windows PowerShell, else cmd.exe. Only what an administrator
// writes is asked, never PATH or the environment, which the user sets. The Store's PowerShell 7 is not used: its folder is
// named after its version and goes away at every update, under a hostd that keeps the path it started with.
func interactiveShell(programFiles, system string, installed []string) string {
	paths := []string{filepath.Join(programFiles, "PowerShell", "7", "pwsh.exe")}
	for _, folder := range installed {
		paths = append(paths, filepath.Join(folder, "pwsh.exe"))
	}
	for _, path := range append(paths, filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")) {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return filepath.Join(system, "cmd.exe")
}

// powerShellVersions is where PowerShell's installer records each installation (its assets/wix/Product.wxs).
const powerShellVersions = `SOFTWARE\Microsoft\PowerShellCore\InstalledVersions`

// installedPowerShells are the folders of the released (not preview) PowerShells recorded under path.
func installedPowerShells(root registry.Key, path string) []string {
	versions, err := registry.OpenKey(root, path, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	defer versions.Close()
	names, _ := versions.ReadSubKeyNames(-1)
	var folders []string
	for _, name := range names {
		key, err := registry.OpenKey(root, path+`\`+name, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		version, _, versionErr := key.GetStringValue("SemanticVersion")
		folder, _, folderErr := key.GetStringValue("InstallLocation")
		_ = key.Close()
		if versionErr == nil && folderErr == nil && !strings.Contains(version, "-") && filepath.IsAbs(folder) {
			folders = append(folders, filepath.Clean(folder))
		}
	}
	return folders
}

func machineInteractiveShell() (string, error) {
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return "", errors.Join(errors.New("find the Program Files folder for the terminal shell"), err)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return "", errors.Join(errors.New("find the Windows system folder for the terminal shell"), err)
	}
	return interactiveShell(programFiles, system, installedPowerShells(registry.LOCAL_MACHINE, powerShellVersions)), nil
}

func validatedMachineShell(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		var err error
		if path, err = machineInteractiveShell(); err != nil {
			return "", errors.Join(ErrProductionInvalid, err)
		}
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", ErrProductionInvalid
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", ErrProductionInvalid
	}
	return path, nil
}

func validateMachineWorkspace(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ErrProductionInvalid
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrProductionInvalid
	}
	// The Unix check's EvalSymlinks: Go does not resolve junctions on Windows, so the opened directory's final
	// path must spell the given one, which refuses a link or junction in any component.
	resolved, err := finalDirectoryPath(path)
	if err != nil || !strings.EqualFold(resolved, windowssecurity.LongPath(path)) {
		return ErrProductionInvalid
	}
	return nil
}

// finalDirectoryPath opens dir, following every link and junction, and returns its final DOS path.
func finalDirectoryPath(dir string) (resolved string, resultErr error) {
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, windows.CloseHandle(handle)) }()
	buffer := make([]uint16, windows.MAX_PATH)
	for range 2 {
		n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil {
			return "", err
		}
		if n < uint32(len(buffer)) {
			resolved = windows.UTF16ToString(buffer[:n])
			if strings.HasPrefix(resolved, `\\?\UNC\`) {
				return `\\` + strings.TrimPrefix(resolved, `\\?\UNC\`), nil
			}
			return strings.TrimPrefix(resolved, `\\?\`), nil
		}
		buffer = make([]uint16, n)
	}
	return "", errors.New("the workspace path changed while it was read")
}

func newProductionAvailabilityHostClient(timeout time.Duration) (*availability.HostClient, error) {
	return availability.NewHostClient(statedir.AdminPipe(), timeout)
}

func cleanupProductionManagedSSH(ctx context.Context, _ runtimeidentity.Registration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := reconcilePlatformAuthorizedKeys(filepath.Join(statedir.Base(), "ssh"), 0, nil)
	return err
}
