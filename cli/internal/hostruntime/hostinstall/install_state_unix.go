//go:build darwin || linux

package hostinstall

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/environmentkey"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

type installJournal struct {
	PreviousMetadata []byte               `json:"previous_metadata"`
	MetadataCaptured bool                 `json:"metadata_captured"`
	Source           installsource.Source `json:"source"`
	Schema           string               `json:"schema"`
	Stage            string               `json:"stage"`
	HadWorker        bool                 `json:"had_worker"`
	UpdatedAt        time.Time            `json:"updated_at"`
	// Pending is the request a first enrollment installs (no PreviousMetadata): recovery of a killed enrollment
	// rebuilds its services and catalogue from it, since no installation record exists yet.
	Pending json.RawMessage `json:"pending,omitempty"`
	// PreviousSessionOwner is the catalogue row of the candidate's generation as it was before the attempt, when one
	// existed (a retired owner's archive, which a downgrade rewrites). It is journaled before the rewrite so that the
	// recovery of a killed attempt puts the row back instead of forgetting it.
	PreviousSessionOwner *sessionowner.Descriptor `json:"previous_session_owner,omitempty"`
}

func newInstallJournal(paths installPaths, source installsource.Source) (installJournal, error) {
	hadWorker, probeErr := checkRegularFile(paths.worker)
	if probeErr != nil && !installNotExistOnly(probeErr) {
		return installJournal{}, probeErr
	}
	journal := installJournal{Source: source, Schema: journalSchemaV1, Stage: "prepared", HadWorker: hadWorker, UpdatedAt: time.Now().UTC(), MetadataCaptured: true}
	info, err := os.Lstat(paths.metadata)
	if installNotExistOnly(err) {
		return journal, nil
	}
	if err != nil {
		return installJournal{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || ownerUID(info) != 0 || info.Size() > 128<<10 {
		return installJournal{}, ErrInvalidRequest
	}
	journal.PreviousMetadata, err = readProtectedInstallState(paths.metadata, 128<<10)
	return journal, err
}

// installerStateDir is the root-owned directory of the installation's own records on platform.
func installerStateDir(platform string) string {
	if platform == "darwin" {
		return "/Library/Application Support/Paperboat"
	}
	return "/var/lib/paperboat-installer"
}

// InstallMetadataPath is the installation record that uninstall, reset and the purge read.
func InstallMetadataPath(platform string) string {
	return filepath.Join(installerStateDir(platform), "install-metadata.json")
}

// InstalledOperatorUID is the account the installation runs as, from its root-protected record. Whoever runs a
// later privileged step (another administrator) need not be that account.
func InstalledOperatorUID() (int, error) {
	if os.Geteuid() != 0 {
		return -1, ErrNotPrivileged
	}
	request, err := loadRecordedInstall(platformPaths().metadata)
	if err != nil {
		return -1, err
	}
	return request.UID, nil
}

// loadRecordedInstall reads the installation record for a root step that has no caller account to bind it to (the
// administrator need not be the operator): it is bound to the operator uid the record itself holds.
func loadRecordedInstall(path string) (Request, error) {
	if os.Geteuid() != 0 {
		return Request{}, ErrNotPrivileged
	}
	body, err := readProtectedInstallState(path, 128<<10)
	if err != nil {
		return Request{}, err
	}
	var record struct {
		UID *int `json:"uid"`
	}
	if err := json.Unmarshal(body, &record); err != nil || record.UID == nil {
		return Request{}, hostInstallFailure("reading installation state failed", ErrInvalidRequest, err)
	}
	return loadInstallMetadata(path, *record.UID)
}

func platformPaths() installPaths {
	layout, err := service.DefaultLayout(runtime.GOOS)
	if err != nil {
		panic(hostInstallFailure("unsupported Unix service layout", err))
	}
	installerState, runtimeState := installerStateDir(runtime.GOOS), "/var/lib/paperboat"
	if runtime.GOOS == "darwin" {
		runtimeState = installerState
	}
	p := installPaths{instance: systemInstance, root: layout.InstallRoot, installerState: installerState, runtimeState: runtimeState}
	p.worker = layout.Binary
	// Release slots are kept in a dedicated root-owned directory so the
	// updater can atomically stage, promote, and roll back without touching the
	// command path or relying on a caller-controlled location.
	p.workerNext = layout.BinaryStaged
	p.workerRollback = layout.BinaryRollback
	p.journal = filepath.Join(installerState, "install-journal.json")
	p.metadata = InstallMetadataPath(runtime.GOOS)
	p.hostdToken = filepath.Join(runtimeState, "hostd.token")
	p.hostdSocket = layout.HostdSocket
	p.updaterSocket = layout.UpdaterSocket
	p.updateState = layout.UpdateStateRoot
	if runtime.GOOS != "darwin" {
		p.environmentCredentialDirectory = filepath.Join(installerState, "environment")
		p.environmentCredential = filepath.Join(p.environmentCredentialDirectory, "host-key.cred")
		p.environmentCredentialMetadata = filepath.Join(p.environmentCredentialDirectory, "host-key.json")
	}
	return p
}

// RuntimeStateDir is the root-owned runtime state directory. The host
// service keeps its availability policy and power baseline here, beside hostd's
// token, so uninstall restores and removes exactly what it wrote.
func RuntimeStateDir(_ int) string { return platformPaths().runtimeState }

// LoadEnrolledOwner returns the committed, root-protected installation
// identity for the enrolled host runtime. The privileged updater uses this
// to launch owner-scoped readiness probes without trusting caller input.
func LoadEnrolledOwner(uid int) (Request, error) {
	if os.Geteuid() != 0 {
		return Request{}, ErrNotPrivileged
	}
	return loadInstallMetadata(platformPaths().metadata, uid)
}

// writeNewHostdToken creates the token with temp file + rename, so a crash or a full disk leaves either no
// token or a complete one, never the empty file an in-place write leaves and a later install would keep.
func writeNewHostdToken(path string) error {
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return err
	}
	return atomicfile.Write(path, token, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

func ensureHostdToken(paths installPaths, request Request) error {
	// Hostd runs as the enrolled user, while the token directory is root-owned.
	// Keep the directory non-writable to that user but traversable so hostd can
	// read its 0600 token file. The file itself is owned by that user, so the process the token
	// authenticates can rewrite it: accepted, because hostd and the user's other processes are the same trust
	// domain (a compromised hostd already has the user's whole account), and the alternative has no safe form here:
	// a root-owned file readable through the group would be readable by every local user on macOS, where the
	// enrolled user's group is the shared "staff" (audit C #36; tailscaled avoids it by running as root).
	if err := secureRootDirectory(filepath.Dir(paths.hostdToken), 0o755); err != nil {
		return err
	}
	info, err := os.Lstat(paths.hostdToken)
	if installNotExistOnly(err) {
		if err := writeNewHostdToken(paths.hostdToken); err != nil {
			return err
		}
	} else if err != nil {
		return hostInstallFailure("inspect existing runtime token", err)
	} else if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 {
		return ErrInvalidRequest
	}
	if err := os.Chown(paths.hostdToken, request.UID, request.GID); err != nil {
		return err
	}
	return os.Chmod(paths.hostdToken, 0o600)
}

func ensureManagedDirectories(paths installPaths, request Request) error {
	// hostd runs as the enrolled account and must be able to create its
	// authenticated socket and fence state. The updater remains root-owned.
	if request.Platform == "darwin" {
		// The parent of hostd's socket directory survives a reboot only when root made it (see service.DefaultLayout).
		if err := secureRootDirectory(filepath.Dir(filepath.Dir(paths.hostdSocket)), 0o755); err != nil {
			return err
		}
	}
	for _, directory := range []string{filepath.Dir(paths.hostdSocket), filepath.Join(paths.runtimeState, "hostd")} {
		if err := secureManagedUserDirectory(directory, 0o700, request.UID, request.GID); err != nil {
			return err
		}
	}
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{
		{filepath.Dir(paths.updaterSocket), 0o755},
		{paths.updateState, 0o700},
		{filepath.Join(paths.root, "releases"), 0o755},
		{filepath.Dir(paths.worker), 0o755},
	} {
		if err := secureRootDirectory(item.path, item.mode); err != nil {
			return err
		}
	}
	return nil
}

func ensureEnvironmentHostCredential(ctx context.Context, paths installPaths, request Request) (bool, error) {
	if request.Platform != "linux" {
		return false, nil
	}
	if request.InstallationGeneration < 1 {
		return false, ErrInvalidRequest
	}
	return environmentkey.EnsureSystemdCredential(ctx, environmentkey.ProvisionConfig{
		CiphertextPath: paths.environmentCredential,
		MachineID:      request.UserMachineID, Generation: uint64(request.InstallationGeneration),
	})
}

// secureManagedUserDirectory accepts the two owners that can safely have
// created a runtime socket directory: root from a prior installation, or the
// enrolled account from a running hostd. It rejects every other owner and
// never follows symlinks before transferring ownership to the enrolled user.
func secureManagedUserDirectory(path string, mode os.FileMode, uid, gid int) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ErrInvalidRequest
	}
	info, err := os.Lstat(path)
	if installNotExistOnly(err) {
		if err := os.MkdirAll(path, mode); err != nil {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o022 != 0 {
		return ErrInvalidRequest
	}
	owner := ownerUID(info)
	if owner != 0 && owner != uid {
		return ErrInvalidRequest
	}
	if err := os.Chown(path, uid, gid); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func writeInstallMetadata(path string, request Request) error {
	if err := secureRootDirectory(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, body, atomicfile.Options{Mode: 0o600, OwnerUID: os.Geteuid(), OwnerGID: -1})
}

func loadInstallMetadata(path string, sudoUID int) (Request, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Request{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 || ownerUID(info) != 0 || info.Size() < 1 || info.Size() > 128<<10 {
		return Request{}, ErrInvalidRequest
	}
	body, err := readProtectedInstallState(path, 128<<10)
	if err != nil {
		return Request{}, err
	}
	request, err := decodeInstallRequest(body, sudoUID)
	if err != nil {
		return Request{}, err
	}
	if !request.EnrollmentPending && request.InstallationGeneration < 1 {
		return Request{}, ErrInvalidRequest
	}
	return request, nil
}

// decodeInstallRequest reads a recorded request and checks that it names this platform and sudoUID's exact account.
func decodeInstallRequest(body []byte, sudoUID int) (Request, error) {
	request, err := Decode(strings.NewReader(string(body)))
	if err != nil {
		return Request{}, hostInstallFailure("reading installation state failed", ErrInvalidRequest, err)
	}
	if request.Schema != SchemaV1 || request.Platform != runtime.GOOS || !validRunIdentity(request) || request.UID < 0 || request.UID != sudoUID {
		return Request{}, ErrInvalidRequest
	}
	account, err := user.Lookup(request.User)
	if err != nil {
		return Request{}, hostInstallFailure("reading installation state failed", ErrInvalidRequest, err)
	}
	if account.Uid != strconv.Itoa(request.UID) || account.Gid != strconv.Itoa(request.GID) || account.HomeDir != request.Home {
		return Request{}, ErrInvalidRequest
	}
	group, err := user.LookupGroup(request.Group)
	if err != nil {
		return Request{}, hostInstallFailure("reading installation state failed", ErrInvalidRequest, err)
	}
	if group.Gid != strconv.Itoa(request.GID) {
		return Request{}, ErrInvalidRequest
	}
	return request, nil
}

func stageBinary(source, destination string, identity installsource.Source) (resultErr error) {
	defer diagnostics.UpdateStep("protected_binary_stage")()
	if err := identity.Verify(source); err != nil {
		return err
	}
	if err := ensureInstallTree(filepath.Dir(destination)); err != nil {
		return err
	}
	if err := secureRootDirectory(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("installation cleanup failed", resultErr, input.Close()) }()
	//paperboat:allow-source-policy atomic-replacement owner=host-install reason=streamed-binary-staging
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".binary-*")
	if diskFull(err) {
		return hostInstallFailure("staging installation failed: no free disk space", ErrInsufficientSpace, err)
	}
	if err != nil {
		return err
	}
	path := temporary.Name()
	defer func() {
		resultErr = withCleanup("staged installation cleanup failed", resultErr, removeInstallFile(path))
	}()
	if err := temporary.Chmod(0o755); err != nil {
		return hostInstallFailure("staging installation failed", err, temporary.Close())
	}
	written, err := atomicfile.SyncedCopy(temporary, io.LimitReader(input, 256<<20+1))
	if diskFull(err) {
		return hostInstallFailure("staging installation failed: no free disk space", ErrInsufficientSpace, err, temporary.Close())
	}
	if err != nil || written < 1 || written > 256<<20 {
		return hostInstallFailure("staging installation failed", ErrInvalidRequest, err, temporary.Close())
	}
	if err := temporary.Sync(); err != nil {
		if diskFull(err) {
			return hostInstallFailure("staging installation failed: no free disk space", ErrInsufficientSpace, err, temporary.Close())
		}
		return hostInstallFailure("staging installation failed", err, temporary.Close())
	}
	if err := temporary.Close(); err != nil {
		if diskFull(err) {
			return hostInstallFailure("staging installation failed: no free disk space", ErrInsufficientSpace, err)
		}
		return err
	}
	if err := identity.Verify(path); err != nil {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=host-install reason=verified-stage-publication
	if err := os.Rename(path, destination); err != nil {
		return err
	}
	return nil
}

// activatePreparedCandidate moves the staged candidate into the fixed worker slot. The staged file
// is consumed by the move, so the returned request names the installed worker: every later step
// (session-owner and carrier pins) copies from it, never from the staging path that no longer exists.
func activatePreparedCandidate(request Request, paths installPaths) (Request, error) {
	//paperboat:allow-source-policy atomic-replacement owner=host-install reason=verified-binary-activation
	if err := os.Rename(paths.workerNext, paths.worker); err != nil {
		return request, err
	}
	request.Executable = paths.worker
	return request, nil
}

func activateBinary(current, next, rollback string) error {
	if err := os.Remove(rollback); err != nil && !installNotExistOnly(err) {
		return err
	}
	if info, err := os.Lstat(current); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || ownerUID(info) != 0 {
			return ErrInvalidRequest
		}
		//paperboat:allow-source-policy atomic-replacement owner=host-install reason=current-binary-rollback-stage
		if err := os.Rename(current, rollback); err != nil {
			return err
		}
	} else if !installNotExistOnly(err) {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=host-install reason=verified-binary-activation
	return os.Rename(next, current)
}

func rollbackFiles(paths installPaths, journal installJournal) error {
	var result error
	for _, item := range []struct {
		current, rollback string
		had               bool
	}{{paths.worker, paths.workerRollback, journal.HadWorker}} {
		rollbackExists, probeErr := checkRegularFile(item.rollback)
		if probeErr != nil && !installNotExistOnly(probeErr) {
			result = hostInstallFailure("installation rollback inspection failed", result, probeErr)
			continue
		}
		if rollbackExists || !item.had {
			if err := os.Remove(item.current); err != nil && !installNotExistOnly(err) {
				result = errors.Join(result, err)
			}
		}
		if item.had && rollbackExists {
			//paperboat:allow-source-policy atomic-replacement owner=host-install reason=journaled-install-rollback
			if err := os.Rename(item.rollback, item.current); err != nil {
				result = errors.Join(result, err)
			}
		} else if !item.had {
			result = hostInstallFailure("installation rollback cleanup failed", result, removeInstallFile(item.rollback))
		}
	}
	result = hostInstallFailure("installation rollback cleanup failed", result, removeInstallFile(paths.workerNext))
	if result != nil {
		return result
	}
	if journal.MetadataCaptured {
		if len(journal.PreviousMetadata) > 0 {
			if err := atomicfile.Write(paths.metadata, journal.PreviousMetadata, atomicfile.Options{Mode: 0600, OwnerUID: 0, OwnerGID: -1}); err != nil {
				return err
			}
		} else if err := os.Remove(paths.metadata); err != nil && !installNotExistOnly(err) {
			return err
		}
	}
	if err := updated.RollbackUnixNativeInstall(paths.updateState); err != nil {
		return err
	}
	return removeJournal(paths.journal)
}

func recoverInterrupted(paths installPaths) (bool, error) {
	journal, err := loadJournal(paths.journal)
	if installNotExistOnly(err) {
		return false, updated.CommitUnixNativeInstall(paths.updateState)
	}
	if err != nil {
		return false, err
	}
	return true, rollbackFiles(paths, journal)
}

func writeJournal(path string, journal installJournal) error {
	if err := secureRootDirectory(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	body, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, body, atomicfile.Options{Mode: 0o600, OwnerUID: os.Geteuid(), OwnerGID: -1})
}

func loadJournal(path string) (installJournal, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return installJournal{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() > 256<<10 || ownerUID(info) != 0 {
		return installJournal{}, ErrInvalidRequest
	}
	body, err := readProtectedInstallState(path, 256<<10)
	if err != nil {
		return installJournal{}, err
	}
	var journal installJournal
	if err := decodeInstallJSON(strings.NewReader(string(body)), &journal, 256<<10); err != nil {
		return installJournal{}, err
	}
	if journal.Schema != journalSchemaV1 || !slices.Contains([]string{"prepared", "binaries_activated", "services_started"}, journal.Stage) {
		return installJournal{}, ErrInvalidRequest
	}
	return journal, nil
}

func removeJournal(path string) (resultErr error) {
	err := os.Remove(path)
	if installNotExistOnly(err) {
		return nil
	}
	if err != nil {
		return err
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("installation cleanup failed", resultErr, directory.Close()) }()
	return directory.Sync()
}

func removeInstalledFiles(ctx context.Context, paths installPaths, uid int) error {
	keep, _ := ctx.Value(resetCLIContextKey{}).(string)
	var result error
	carrierSocket := ""
	if paths.hostdSocket != "" {
		carrierSocket = paths.hostdSocket + ".carrier"
	}
	for _, path := range []string{
		paths.worker, paths.workerNext, paths.workerRollback,
		paths.metadata,
		paths.hostdToken, paths.hostdSocket, carrierSocket, paths.updaterSocket,
		paths.environmentCredential, paths.environmentCredentialMetadata,
		filepath.Join(paths.runtimeState, "power-baseline.json"),
		filepath.Join(paths.runtimeState, "availability-policy.json"),
		filepath.Join(paths.runtimeState, "update-current.json"),
		filepath.Join(paths.runtimeState, "update-journal.json"),
		filepath.Join(paths.runtimeState, "update-rollbacks.json"),
		filepath.Join(paths.runtimeState, "privileged-updates", "update-current.json"),
		filepath.Join(paths.runtimeState, "privileged-updates", "update-journal.json"),
		filepath.Join(paths.runtimeState, "privileged-updates", "update-rollbacks.json"),
		filepath.Join(paths.runtimeState, "privileged-updates"),
	} {
		if path == "" || path == keep {
			continue
		}
		if err := os.Remove(path); err != nil && !installNotExistOnly(err) {
			result = errors.Join(result, err)
		}
	}
	// hostd's state directory holds more than fence.json: a stopping hostd writes its goodbye marker there and
	// `pb service stop` parks the machine with owner-stopped, so a plain remove of the directory failed with
	// ENOTEMPTY and failed the whole uninstall. It is Paperboat's alone: remove it with everything in it.
	for _, directory := range []string{filepath.Join(paths.runtimeState, "hostd"), paths.environmentCredentialDirectory, paths.updateState, filepath.Dir(paths.updaterSocket), filepath.Join(paths.root, "releases")} {
		if directory == "" || directory == "." || directory == string(filepath.Separator) || !filepath.IsAbs(directory) {
			continue
		}
		if err := RemovePathPreservingCLI(ctx, directory, keep); err != nil {
			result = errors.Join(result, err)
		}
	}
	result = errors.Join(result, purgeOwnedState(ctx, paths, keep))
	// Preserved account-private control directories are removed only after
	// every owning native role is uninstalled. Never recursively delete an
	// unexpected entry in this shared lifetime namespace.
	if runtime.GOOS == "darwin" && paths.hostdSocket != "" {
		if err := os.RemoveAll(filepath.Dir(paths.hostdSocket)); err != nil {
			result = errors.Join(result, err)
		}
	}
	if runtime.GOOS == "linux" && paths.hostdSocket != "" {
		if paths.hostdSocket != platformPaths().hostdSocket {
			return errors.Join(result, ErrInvalidRequest)
		}
		for _, directory := range []string{filepath.Dir(paths.hostdSocket), filepath.Join("/run", "paperboat-carrier")} {
			info, err := os.Lstat(directory)
			if installNotExistOnly(err) {
				continue
			}
			if err != nil {
				result = errors.Join(result, err)
				continue
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0700 || ownerUID(info) != uid {
				result = errors.Join(result, ErrInvalidRequest)
				continue
			}
			if err := os.Remove(directory); err != nil && !installNotExistOnly(err) {
				result = errors.Join(result, err)
			}
		}
	}
	return result
}

// purgeOwnedState removes the host installation's state directories as a whole.
// A symlink in place of a directory is unlinked, never followed.
func purgeOwnedState(ctx context.Context, paths installPaths, keep string) error {
	var result error
	seen := map[string]bool{}
	for _, directory := range []string{paths.runtimeState, paths.installerState} {
		if directory == "" || !filepath.IsAbs(directory) || seen[directory] {
			continue
		}
		seen[directory] = true
		result = errors.Join(result, removeOwnedDirectory(ctx, directory, keep))
	}
	return result
}

func removeOwnedDirectory(ctx context.Context, directory, keep string) error {
	info, err := os.Lstat(directory)
	if installNotExistOnly(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return os.Remove(directory)
	}
	return RemovePathPreservingCLI(ctx, directory, keep)
}

func regularFile(path string) bool {
	regular, err := checkRegularFile(path)
	return err == nil && regular
}

func checkRegularFile(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, ErrInvalidRequest
	}
	return true, nil
}

// lockUnixInstallState owns the directory required before activation locking.
func lockUnixInstallState(ctx context.Context, root string) (io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, ErrInvalidRequest
	}
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		// Validate custody before creating only the lock infrastructure. A shared
		// sticky system temp ancestor is safe when its descendant is root-owned.
		for parent := filepath.Dir(root); ; parent = filepath.Dir(parent) {
			info, err := os.Lstat(parent)
			if err != nil {
				return nil, err
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || ownerUID(info) != 0 || (info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0) {
				return nil, ErrInvalidRequest
			}
			if parent == string(filepath.Separator) {
				break
			}
		}
		if err := os.Mkdir(root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	// Existing entries remain subject to the activation owner's strict checks;
	// never chmod or repair unexpected state to obtain admission.
	return updated.LockUnixNativeInstall(ctx, root)
}

type heldLock struct{}

func (heldLock) Close() error { return nil }

// lockInstallStateUnlessHeld takes the activation lock unless this process already holds it. flock on a second open
// file description of activation.lock conflicts even within one process, so re-locking waits out the caller's context.
func lockInstallStateUnlessHeld(ctx context.Context, root string, held bool) (io.Closer, error) {
	if held {
		return heldLock{}, ctx.Err()
	}
	lock, err := lockUnixInstallState(ctx, root)
	if err == nil && lock == nil {
		return heldLock{}, nil
	}
	return lock, err
}

func secureRootDirectory(path string, mode os.FileMode) error {
	if err := mkdirAllExactMode(path, mode); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || ownerUID(info) < 0 || !usermode.TrustedOwner(uint32(ownerUID(info))) {
		return ErrInvalidRequest
	}
	return os.Chmod(path, mode)
}

// mkdirAllExactMode creates path and its missing ancestors with explicit modes (ancestors 0755, path mode):
// under a strict root umask (077) MkdirAll left new parents 0700, unreachable by the enrolled account.
func mkdirAllExactMode(path string, mode os.FileMode) error {
	var missing []string
	for current := path; ; current = filepath.Dir(current) {
		if _, err := os.Lstat(current); err == nil {
			break
		} else if !installNotExistOnly(err) {
			return err
		}
		missing = append(missing, current)
		if filepath.Dir(current) == current {
			break
		}
	}
	for i := len(missing) - 1; i >= 0; i-- {
		want := os.FileMode(0o755)
		if i == 0 {
			want = mode
		}
		err := os.Mkdir(missing[i], want)
		if err == nil {
			err = os.Chmod(missing[i], want)
		}
		if err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

// ensureInstallTree repairs to 0755 (via secureRootDirectory: no symlinks, root-owned) each directory from
// Paperboat's binaries-only install base down to directory, so a host left 0700 installs again.
func ensureInstallTree(directory string) error {
	layout, err := service.DefaultLayout(runtime.GOOS)
	if err != nil {
		return err
	}
	return ensureInstallTreeUnder(layout.InstallRoot, directory)
}

func ensureInstallTreeUnder(base, directory string) error {
	rel, err := filepath.Rel(base, directory)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return nil
	}
	path := base
	for _, part := range append([]string{"."}, strings.Split(rel, "/")...) {
		path = filepath.Join(path, part)
		if err := secureRootDirectory(path, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// HostdTokenPath is the system installation's hostd token: written by the root installer, owned by the recorded
// operator (mode 0600) inside a root-owned 0755 directory. Any account can stat it, so its owner names the operator
// without root and without reading the root-only install record; its absence means there is no system install.
func HostdTokenPath() string { return platformPaths().hostdToken }
