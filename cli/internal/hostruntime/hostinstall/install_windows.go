//go:build windows

// Package hostinstall owns the fixed, machine-wide Windows runtime layout.
// It deliberately accepts no caller-selected service executable or service
// name: installation material is verified before this package is called and
// every durable path below is part of Paperboat's native layout.
package hostinstall

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/diskspace"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/binarytarget"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/nativesignature"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtimeport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/processlaunch"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	winenv "github.com/pinksaucepasta/paperboat/cli/internal/windowsenvironment"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsfirewall"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	SchemaV1                       = "paperboat.host-install/v1"
	windowsReleasePreflightTimeout = 2 * time.Minute
)

var (
	ErrInvalidRequest = errors.New("invalid privileged installation request")
	ErrNotPrivileged  = errors.New("privileged installation requires administrator approval")
	ErrNotInstalled   = errors.New("Paperboat Windows host runtime is not installed")

	removePaperboatSSHService           = windowsopenssh.RemoveServiceOwned
	removePaperboatSSHState             = windowsopenssh.RemovePaperboatState
	setupPaperboatSSH                   = windowsopenssh.Setup
	isAdministratorForStandaloneInstall = isAdministrator
	verifyStandaloneReleaseForInstall   = verifyStandaloneRelease
	purgeStandaloneInstall              = func(context.Context) error { return nil }
)

// WindowsRollbackIdentity is supplied only by the privileged native-install coordinator.
type WindowsRollbackIdentity struct {
	Source installsource.Source
	Signed bool
}

type Request struct {
	UpdateBundle           string                   `json:"update_bundle,omitempty"`
	Force                  bool                     `json:"force,omitempty"`
	SuppliedUpdate         bool                     `json:"supplied_update,omitempty"`
	RollbackIdentity       *WindowsRollbackIdentity `json:"-"`
	Schema                 string                   `json:"schema"`
	Platform               string                   `json:"platform"`
	User                   string                   `json:"user"`
	UID                    int                      `json:"uid"`
	Group                  string                   `json:"group"`
	GID                    int                      `json:"gid"`
	OwnerSID               string                   `json:"owner_sid,omitempty"`
	Executable             string                   `json:"executable"`
	Artifact               bootstrap.ArtifactTarget `json:"artifact"`
	Source                 installsource.Source     `json:"source"`
	SessionOwnerGeneration string                   `json:"session_owner_generation,omitempty"`
	Home                   string                   `json:"home"`
	Path                   string                   `json:"path"`
	StateRoot              string                   `json:"state_root"`
	WorkspaceRoot          string                   `json:"workspace_root"`
	ControlURL             string                   `json:"control_url"`
	UserMachineID          string                   `json:"machine_id"`
	Shell                  string                   `json:"shell"`
	HelperListenAddress    string                   `json:"helper_listen_address"`
	EnrollmentPending      bool                     `json:"enrollment_pending"`
}

// WindowsRuntimeConfig is the protected input consumed by Paperboat SCM
// entries. It contains no command line and cannot redirect an SCM service.
type WindowsRuntimeConfig struct {
	SessionOwnerGeneration string                   `json:"session_owner_generation,omitempty"`
	Schema                 string                   `json:"schema"`
	Instance               string                   `json:"instance"`
	OwnerSID               string                   `json:"owner_sid"`
	User                   string                   `json:"user"`
	StateRoot              string                   `json:"state_root"`
	Workspace              string                   `json:"workspace_root"`
	ControlURL             string                   `json:"control_url"`
	ListenAddress          string                   `json:"listen_address"`
	MachineID              string                   `json:"machine_id"`
	EnrollmentPending      bool                     `json:"enrollment_pending"`
	TokenFile              string                   `json:"token_file"`
	InstalledAt            time.Time                `json:"installed_at"`
	Committed              bool                     `json:"committed"`
	Artifact               bootstrap.ArtifactTarget `json:"artifact"`
	Source                 installsource.Source     `json:"source"`
	RollbackSource         *installsource.Source    `json:"rollback_source,omitempty"`
	RollbackSigned         bool                     `json:"rollback_signed,omitempty"`
	// HostdSocket is the installed hostd generation's lifecycle pipe (windowsHostdSocket): the one place every local
	// client (CLI, doctor, updater, carrier descriptor) takes it from. HandoverFrom is the generation it replaced,
	// whose worker listener the new hostd takes over; empty when there was none.
	HostdSocket  string `json:"hostd_socket"`
	HandoverFrom string `json:"handover_from,omitempty"`
}

// windowsHostdSocket names one hostd generation's lifecycle pipe; its workloads and handover pipes add a suffix.
// Each generation has its own names, so an update's hostd serves beside the previous one (a named pipe cannot be
// bound again while the old generation still has a client on it). Only the runtime config and the carrier
// descriptor are written from it; clients read those.
func windowsHostdSocket(instance, generation string) (string, error) {
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return "", err
	}
	if !sessionowner.ValidGeneration(generation) {
		return "", ErrInvalidRequest
	}
	return layout.HostdSocket + "-" + generation, nil
}

// windowsHostdSockets returns the config's hostd pipe and the one it hands over from, for a new installation of
// source replacing previous (nil on a first installation).
func windowsHostdSockets(instance string, source installsource.Source, previous *WindowsRuntimeConfig) (string, string, error) {
	generation, err := sourceGeneration(source)
	if err != nil {
		return "", "", err
	}
	socket, err := windowsHostdSocket(instance, generation)
	if err != nil || previous == nil || previous.HostdSocket == socket {
		return socket, "", err
	}
	return socket, previous.HostdSocket, nil
}

const windowsConfigSchema = "paperboat.windows-runtime-install/v1"

func Decode(reader io.Reader) (Request, error) {
	var request Request
	if err := decodeInstallJSON(reader, &request, 128<<10); err != nil {
		return Request{}, err
	}
	return request, nil
}

var windowsProgramDataRoot = `C:\ProgramData\Paperboat`

func WindowsProgramDataRoot() string { return windowsProgramDataRoot }

// WindowsSessionOwnerLogPath is where an account's session owners write their stdout and stderr (one file for all
// its generations, like the Unix units' log); the uninstall removes it (purgeWindowsSharedResidue).
func WindowsSessionOwnerLogPath(instance string) string {
	return filepath.Join(WindowsProgramDataRoot(), "PaperboatSessionOwner-"+instance+".log")
}

// WindowsHostdLogPath is where an account's hostd writes its stdout and stderr, the data-carrier lifecycle lines
// among them (one file for all its generations); the uninstall removes it (purgeWindowsSharedResidue).
func WindowsHostdLogPath(instance string) string {
	return filepath.Join(WindowsProgramDataRoot(), "PaperboatHostd-"+instance+".log")
}

func WindowsInstallConfigPath() string {
	return filepath.Join(WindowsProgramDataRoot(), "runtime-install.json")
}
func WindowsHostdTokenPath() string { return filepath.Join(WindowsProgramDataRoot(), "hostd.token") }

func WindowsInstanceRoot(instance string) (string, error) {
	if !validWindowsInstance(instance) {
		return "", ErrInvalidRequest
	}
	return filepath.Join(WindowsProgramDataRoot(), "users", instance), nil
}

func WindowsInstanceConfigPath(instance string) (string, error) {
	root, err := WindowsInstanceRoot(instance)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "runtime-install.json"), nil
}

func WindowsInstanceTokenPath(instance string) (string, error) {
	root, err := WindowsInstanceRoot(instance)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "hostd.token"), nil
}

func validWindowsInstance(instance string) bool {
	if len(instance) != 25 || instance[0] != 'u' {
		return false
	}
	_, err := hex.DecodeString(instance[1:])
	return err == nil && strings.ToLower(instance) == instance
}

func WindowsInstanceForSID(ownerSID string) (string, error) {
	if !validSID(ownerSID) {
		return "", ErrInvalidRequest
	}
	instance, err := service.WindowsUserInstance(ownerSID)
	if err != nil {
		return "", hostInstallFailure("resolve Windows installation instance", ErrInvalidRequest, err)
	}
	if !validWindowsInstance(instance) {
		return "", ErrInvalidRequest
	}
	return instance, nil
}

func WindowsLayoutForInstance(instance string) (service.Layout, error) {
	if !validWindowsInstance(instance) {
		return service.Layout{}, ErrInvalidRequest
	}
	// Reconstruct through the fixed base without accepting an arbitrary path.
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		return service.Layout{}, err
	}
	layout.Instance = instance
	layout.InstallRoot = filepath.Join(layout.InstallRoot, "users", instance)
	layout.ReleasesRoot = filepath.Join(layout.InstallRoot, "releases")
	layout.Binary = filepath.Join(layout.InstallRoot, "bin", "pb.exe")
	layout.BinaryRollback = filepath.Join(layout.ReleasesRoot, "pb.rollback.exe")
	layout.BinaryStaged = filepath.Join(layout.ReleasesRoot, "pb.staged.exe")
	layout.UpdateStateRoot = filepath.Join(layout.UpdateStateRoot, "users", instance)
	layout.HostdSocket += "-" + instance
	layout.UpdaterSocket = `\\.\pipe\PaperboatUpdatedControl-` + instance
	return layout, layout.Validate()
}

// InstallStandaloneBinary is the single Windows bootstrap elevation path.
// The downloaded pb.exe invokes this command itself, so no launcher or
// updater executable is fetched or installed separately.
func InstallStandaloneBinary(ctx context.Context, source, version string, fresh bool) error {
	return installStandaloneBinary(ctx, source, version, fresh, nil)
}

// InstallStandaloneBinaryWithFreshRecovery is the fresh-install entry point
// used by the command layer when it must recover stale uninstall-helper
// records. The recovery callback runs only after the signed release preflight
// succeeds and immediately before the fresh replacement boundary.
func InstallStandaloneBinaryWithFreshRecovery(ctx context.Context, source, version string, fresh bool, recoverFresh func() error) error {
	return installStandaloneBinary(ctx, source, version, fresh, recoverFresh)
}

func installStandaloneBinary(ctx context.Context, source, version string, fresh bool, recoverFresh func() error) error {
	if !isAdministratorForStandaloneInstall() || ctx == nil || !safeAbsolute(source) || !standaloneVersionPattern.MatchString(version) {
		return ErrInvalidRequest
	}
	repository, err := buildinfo.ReleaseRepository()
	if err != nil {
		return err
	}
	artifact := bootstrap.ArtifactTarget{
		Schema: bootstrap.ArtifactTargetSchemaV1, Kind: bootstrap.ArtifactKindPB, Version: version,
		Platform: "windows", Architecture: runtime.GOARCH, RepositoryURL: repository,
		TargetPath: releaseindex.AssetName("windows", runtime.GOARCH),
	}
	var verifiedTarget releaseindex.Target
	if fresh {
		// A fresh replacement must prove the signed release and the exact source
		// bytes before removing any existing service, credential, or machine state.
		// Pairing performs the same TUF verification later, but doing it there
		// would leave a failed fresh install with its old enrollment already gone.
		var err error
		verifiedTarget, err = verifyStandaloneReleaseForInstall(ctx, source, artifact)
		if err != nil {
			return err
		}
		if recoverFresh != nil {
			if err := recoverFresh(); err != nil {
				return hostInstallFailure("recover prior Windows uninstall helper", err)
			}
		}
		// Dashboard enrollment is a replacement boundary. Remove the old
		// services, credentials, managed SSH host keys, and machine-wide state
		// before staging the verified runtime so a new machine identity cannot
		// inherit authority from an earlier enrollment.
		if err := purgeStandaloneInstall(ctx); err != nil {
			return hostInstallFailure("purge previous Paperboat enrollment", err)
		}
	}
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if layout.Binary == "" {
		return ErrInvalidRequest
	}
	for _, directory := range []string{layout.InstallRoot, layout.ReleasesRoot, filepath.Dir(layout.Binary), filepath.Dir(filepath.Join(layout.ReleasesRoot, "pb.rollback"))} {
		if err := ensureWindowsDirectory(directory, ""); err != nil {
			return err
		}
	}
	if err := winenv.EnsureMachinePath(filepath.Dir(layout.Binary)); err != nil {
		return hostInstallFailure("register Paperboat command path", err)
	}
	rollback := filepath.Join(layout.ReleasesRoot, "pb.rollback")
	if fresh {
		installSource := installsource.Source{Version: version, Platform: "windows", Architecture: runtime.GOARCH, SHA256: verifiedTarget.SHA256, Length: verifiedTarget.Length, Distribution: installsource.Official, AutomaticUpdates: true}
		return stageWindowsBinary(ctx, source, layout.Binary, rollback, installSource, "", &verifiedTarget)
	}
	installSource, err := installsource.Inspect(source, version, installsource.Official)
	if err != nil {
		return err
	}
	return stageWindowsBinary(ctx, source, layout.Binary, rollback, installSource, "", nil)
}

func verifyStandaloneRelease(ctx context.Context, source string, artifact bootstrap.ArtifactTarget) (returnedTarget releaseindex.Target, resultErr error) {
	if ctx == nil || !safeAbsolute(source) {
		return releaseindex.Target{}, ErrInvalidRequest
	}
	if err := bootstrap.VerifyArtifactTarget(artifact); err != nil {
		return releaseindex.Target{}, hostInstallFailure("invalid signed release target", ErrInvalidRequest, err)
	}
	preflightRoot, err := os.MkdirTemp("", "paperboat-install-preflight-")
	if err != nil {
		return releaseindex.Target{}, hostInstallFailure("prepare signed release preflight", err)
	}
	defer func() {
		resultErr = withCleanup("signed release preflight cleanup failed", resultErr, os.RemoveAll(preflightRoot))
	}()
	preflightCtx, cancelPreflight := context.WithTimeout(ctx, windowsReleasePreflightTimeout)
	defer cancelPreflight()
	index, err := bootstrap.FetchVerifiedReleaseIndex(preflightCtx, artifact.RepositoryURL, preflightRoot, nil, time.Now().UTC())
	if err != nil {
		return releaseindex.Target{}, hostInstallFailure("verify signed release metadata", ErrInvalidRequest, err)
	}
	target, ok := index.Component("pb")
	if !ok || index.Version != artifact.Version || target.TargetPath != artifact.TargetPath || target.Platform != artifact.Platform || target.Architecture != artifact.Architecture {
		return releaseindex.Target{}, hostInstallFailure("signed release metadata does not match requested Paperboat version", ErrInvalidRequest)
	}
	info, err := os.Lstat(source)
	if err != nil {
		return releaseindex.Target{}, hostInstallFailure("inspect downloaded Paperboat release", ErrInvalidRequest, err)
	}
	if !info.Mode().IsRegular() {
		return releaseindex.Target{}, hostInstallFailure("downloaded Paperboat release is not a regular file", ErrInvalidRequest)
	}
	if info.Size() != target.Length {
		return releaseindex.Target{}, hostInstallFailure("downloaded Paperboat release length does not match signed metadata", ErrInvalidRequest)
	}
	file, err := os.Open(source)
	if err != nil {
		return releaseindex.Target{}, hostInstallFailure("open downloaded Paperboat release", ErrInvalidRequest, err)
	}
	digest := sha256.New()
	written, copyErr := io.Copy(digest, io.LimitReader(file, target.Length+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		return releaseindex.Target{}, hostInstallFailure("hash downloaded Paperboat release", ErrInvalidRequest, errors.Join(copyErr, closeErr))
	}
	if written != target.Length || hex.EncodeToString(digest.Sum(nil)) != target.SHA256 {
		return releaseindex.Target{}, hostInstallFailure("downloaded Paperboat release digest does not match signed metadata", ErrInvalidRequest)
	}
	if err := secureWindowsFile(source, ""); err != nil {
		return releaseindex.Target{}, hostInstallFailure("validate downloaded Paperboat release", ErrInvalidRequest, err)
	}
	if err := binarytarget.Validate(source, "windows", artifact.Architecture); err != nil {
		return releaseindex.Target{}, hostInstallFailure("downloaded Paperboat executable format", ErrInvalidRequest, err)
	}
	verifyCtx, cancel := context.WithTimeout(preflightCtx, 30*time.Second)
	defer cancel()
	if err := nativesignature.New(nil).VerifyRelease(verifyCtx, source, "windows", artifact.Architecture, target.AuthenticodeSigned); err != nil {
		return releaseindex.Target{}, hostInstallFailure("downloaded Paperboat Authenticode", ErrInvalidRequest, err)
	}
	return target, nil
}

func LoadWindowsRuntimeConfig() (WindowsRuntimeConfig, error) {
	config, err := readWindowsRuntimeConfig()
	if err != nil {
		return WindowsRuntimeConfig{}, err
	}
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("resolve trusted Windows runtime owner", err)
	}
	fileDACL := windowsRuntimeCurrentFileDACL(config.OwnerSID)
	rootDACL := windowsRuntimeCurrentRootDACL(config.OwnerSID)
	if err := validateWindowsRuntimeSecurity(WindowsProgramDataRoot(), trustedOwner, rootDACL, "root"); err != nil {
		return WindowsRuntimeConfig{}, err
	}
	if err := validateWindowsRuntimeSecurity(WindowsInstallConfigPath(), trustedOwner, fileDACL, "config"); err != nil {
		return WindowsRuntimeConfig{}, err
	}
	if err := secureWindowsFile(WindowsHostdTokenPath(), ""); err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("validate Windows runtime token file", err)
	}
	tokenInfo, err := os.Stat(WindowsHostdTokenPath())
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("inspect Windows runtime token size", err)
	}
	if tokenInfo.Size() != 32 {
		return WindowsRuntimeConfig{}, ErrInvalidRequest
	}
	if err := validateWindowsRuntimeSecurity(WindowsHostdTokenPath(), trustedOwner, fileDACL, "token"); err != nil {
		return WindowsRuntimeConfig{}, err
	}
	return config, nil
}

func LoadWindowsRuntimeConfigForInstance(instance string) (WindowsRuntimeConfig, error) {
	configPath, err := WindowsInstanceConfigPath(instance)
	if err != nil {
		return WindowsRuntimeConfig{}, err
	}
	config, err := readWindowsRuntimeConfigAt(configPath)
	if err != nil {
		return WindowsRuntimeConfig{}, err
	}
	want, err := WindowsInstanceForSID(config.OwnerSID)
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("reading installation state failed", ErrInvalidRequest, err)
	}
	if config.Instance != instance || want != instance {
		return WindowsRuntimeConfig{}, ErrInvalidRequest
	}
	tokenPath, _ := WindowsInstanceTokenPath(instance)
	if config.TokenFile != tokenPath {
		return WindowsRuntimeConfig{}, ErrInvalidRequest
	}
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return WindowsRuntimeConfig{}, err
	}
	root, _ := WindowsInstanceRoot(instance)
	fileDACL := windowsRuntimeCurrentFileDACL(config.OwnerSID)
	if err := validateWindowsRuntimeSecurity(root, trustedOwner, windowsRuntimeCurrentRootDACL(config.OwnerSID), "root"); err != nil {
		return WindowsRuntimeConfig{}, err
	}
	if err := validateWindowsRuntimeSecurity(configPath, trustedOwner, fileDACL, "config"); err != nil {
		return WindowsRuntimeConfig{}, err
	}
	if info, err := os.Stat(tokenPath); err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("inspect Windows runtime token size", err)
	} else if info.Size() != 32 {
		return WindowsRuntimeConfig{}, ErrInvalidRequest
	}
	if err := validateWindowsRuntimeSecurity(tokenPath, trustedOwner, fileDACL, "token"); err != nil {
		return WindowsRuntimeConfig{}, err
	}
	return config, nil
}

func readWindowsRuntimeConfig() (WindowsRuntimeConfig, error) {
	return readWindowsRuntimeConfigAt(WindowsInstallConfigPath())
}

func readWindowsRuntimeConfigAt(path string) (WindowsRuntimeConfig, error) {
	if err := secureWindowsFile(path, ""); err != nil {
		return WindowsRuntimeConfig{}, err
	}
	body, err := readInstallFile(path, 128<<10)
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("reading installation state failed", ErrInvalidRequest, err)
	}
	if len(body) == 0 || len(body) > 128<<10 {
		return WindowsRuntimeConfig{}, ErrInvalidRequest
	}
	config, err := decodeWindowsRuntimeConfig(body)
	if err != nil {
		return WindowsRuntimeConfig{}, err
	}
	return config, nil
}

func decodeWindowsRuntimeConfig(body []byte) (WindowsRuntimeConfig, error) {
	var config WindowsRuntimeConfig
	if err := decodeInstallJSON(strings.NewReader(string(body)), &config, 128<<10); err != nil {
		return WindowsRuntimeConfig{}, err
	}

	if config.ListenAddress == "" {
		// An incomplete installation still needs the runtime's fixed loopback default.
		config.ListenAddress = runtimeport.Primary
	}
	if !validWindowsConfig(config) {
		return WindowsRuntimeConfig{}, ErrInvalidRequest
	}
	return config, nil
}

func migrateLegacyWindowsRuntimeSecurity() (returnedConfig WindowsRuntimeConfig, resultErr error) {
	if allowed, err := checkAdministrator(); err != nil {
		return WindowsRuntimeConfig{}, err
	} else if !allowed {
		return WindowsRuntimeConfig{}, ErrNotPrivileged
	}
	rootHandle, _, err := openWindowsRuntimeObject(WindowsProgramDataRoot(), true)
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("open legacy Windows runtime root", err)
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, windows.CloseHandle(rootHandle))
	}()
	configHandle, configInfo, err := openWindowsRuntimeObject(WindowsInstallConfigPath(), false)
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("open legacy Windows runtime config", err)
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, windows.CloseHandle(configHandle))
	}()
	tokenHandle, tokenInfo, err := openWindowsRuntimeObject(WindowsHostdTokenPath(), false)
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("open legacy Windows runtime token", err)
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, windows.CloseHandle(tokenHandle))
	}()
	if uint64(configInfo.FileSizeHigh)<<32|uint64(configInfo.FileSizeLow) == 0 || uint64(configInfo.FileSizeHigh)<<32|uint64(configInfo.FileSizeLow) > 128<<10 {
		return WindowsRuntimeConfig{}, hostInstallFailure("read legacy Windows runtime config", ErrInvalidRequest)
	}
	configBody := make([]byte, uint64(configInfo.FileSizeHigh)<<32|uint64(configInfo.FileSizeLow))
	for offset := 0; offset < len(configBody); {
		var configRead uint32
		if err := windows.ReadFile(configHandle, configBody[offset:], &configRead, nil); err != nil {
			return WindowsRuntimeConfig{}, hostInstallFailure("read legacy Windows runtime config", ErrInvalidRequest, err)
		}
		if configRead == 0 {
			return WindowsRuntimeConfig{}, hostInstallFailure("read legacy Windows runtime config", ErrInvalidRequest, io.ErrUnexpectedEOF)
		}
		offset += int(configRead)
	}
	config, err := decodeWindowsRuntimeConfig(configBody)
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("read legacy Windows runtime config", err)
	}
	caller, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("resolve Windows repair caller", err)
	}
	if caller == nil || caller.User.Sid == nil || !strings.EqualFold(caller.User.Sid.String(), config.OwnerSID) {
		// The legacy file granted its enrolled owner WRITE_DAC and WRITE_DATA.
		// Bind migration to the elevated identity that explicitly requested the
		// repair so rewritten legacy bytes cannot select another Windows account.
		return WindowsRuntimeConfig{}, hostInstallFailure("validate legacy Windows runtime repair caller", ErrInvalidRequest)
	}
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("resolve trusted Windows runtime owner", err)
	}
	legacyOwner := caller.User.Sid
	legacyFileDACL := windowsRuntimeLegacyFileDACL(config.OwnerSID)
	legacyRootDACL := windowsRuntimeLegacyRootDACL(config.OwnerSID)
	currentFileDACL := windowsRuntimeCurrentFileDACL(config.OwnerSID)
	currentRootDACL := windowsRuntimeCurrentRootDACL(config.OwnerSID)
	if err := checkWindowsRuntimeMigrationHandleSecurity(rootHandle, legacyOwner, trustedOwner, legacyRootDACL, currentRootDACL); err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("validate legacy Windows runtime root security", err)
	}
	if err := checkWindowsRuntimeMigrationHandleSecurity(configHandle, legacyOwner, trustedOwner, legacyFileDACL, currentFileDACL); err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("validate legacy Windows runtime config security", err)
	}
	if uint64(tokenInfo.FileSizeHigh)<<32|uint64(tokenInfo.FileSizeLow) != 32 {
		return WindowsRuntimeConfig{}, hostInstallFailure("validate legacy Windows runtime token file", ErrInvalidRequest)
	}
	if err := checkWindowsRuntimeMigrationHandleSecurity(tokenHandle, legacyOwner, trustedOwner, legacyFileDACL, currentFileDACL); err != nil {
		return WindowsRuntimeConfig{}, hostInstallFailure("validate legacy Windows runtime token security", err)
	}
	allCurrent := true
	for _, item := range []struct {
		handle windows.Handle
		dacl   string
	}{{rootHandle, currentRootDACL}, {configHandle, currentFileDACL}, {tokenHandle, currentFileDACL}} {
		if err := checkWindowsRuntimeHandleSecurity(item.handle, trustedOwner, item.dacl); err != nil {
			if err != ErrInvalidRequest {
				return WindowsRuntimeConfig{}, err
			}
			allCurrent = false
		}
	}

	if allCurrent {
		return WindowsRuntimeConfig{}, hostInstallFailure("validate legacy Windows runtime transition", ErrInvalidRequest)
	}
	// Validate every object before the first mutation. A foreign owner must fail
	// without allowing a partially trusted tree to be adopted. Each subsequent
	// owner+DACL replacement is idempotent, so an interrupted migration can
	// resume from any mixture of the two explicitly supported states.
	for _, item := range []struct {
		handle windows.Handle
		dacl   string
		stage  string
	}{
		{tokenHandle, currentFileDACL, "token"},
		{configHandle, currentFileDACL, "config"},
		{rootHandle, currentRootDACL, "root"},
	} {
		if err := applyWindowsHandleOwnedDACL(item.handle, trustedOwner, item.dacl); err != nil {
			return WindowsRuntimeConfig{}, hostInstallFailure("migrate Windows runtime security", err)
		}
	}
	return config, nil
}

func Install(ctx context.Context, request Request) (resultErr error) {
	if request.EnrollmentPending {
		return installWindows(ctx, request, false, nil)
	}
	if err := Validate(request, 0); err != nil {
		return err
	}
	allowed, err := checkAdministrator()
	if err != nil {
		return err
	}
	if !allowed {
		return ErrNotPrivileged
	}
	unlock, err := LockWindowsNativePublication(ctx)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, unlock()) }()
	layout, err := service.WindowsUserLayout(request.OwnerSID)
	if err != nil {
		return err
	}
	if err := requireWindowsNativeRecoveryOwner(ctx, layout); err != nil {
		return err
	}
	if err := preflightWindowsCarrierCutover(ctx, layout.Instance, request.OwnerSID, request.StateRoot); err != nil {
		return err
	}
	root, _ := WindowsInstanceRoot(layout.Instance)
	if err := ensureWindowsMachineDirectory(root, request.OwnerSID); err != nil {
		return err
	}
	cleanup, err := PrepareWindowsReplacement(ctx, request)
	if err != nil {
		return err
	}
	defer cleanup()
	manager, err := newWindowsLifecycleManager(request, layout, true)
	if err != nil {
		return err
	}
	if err := manager.Recover(ctx); err != nil {
		return err
	}
	return replaceWindowsCandidate(ctx, manager, request, func(ctx context.Context) error { return installWindows(ctx, request, true, nil) })
}

// installWindows replaces the runtime. cutover, when set, runs once everything that leaves the serving runtime
// untouched is ready, immediately before the first service stops: the replacement takes maintenance and its update
// gates there, so hostd keeps answering while the candidate's session owner and OpenSSH generation start. Linux does
// the same (install_unix.go prepareCutover).
func installWindows(ctx context.Context, request Request, lifecycleOwned bool, cutover func(context.Context) error) (resultErr error) {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	if request.EnrollmentPending {
		return installUnboundWindowsBinary(ctx, request)
	}
	if err := Validate(request, 0); err != nil {
		return err
	}
	// lifecycleOwned is explicit caller provenance: the public replacement
	// boundary already holds publication before its lifecycle lock.
	if !lifecycleOwned {
		unlock, err := lockWindowsLocalDaemonMigration(ctx)
		if err != nil {
			return err
		}
		defer func() { resultErr = withCleanup("Windows installation cleanup failed", resultErr, unlock()) }()
	}
	instance, err := WindowsInstanceForSID(request.OwnerSID)
	if err != nil {
		return err
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return err
	}
	if err := request.Source.Verify(request.Executable); err != nil {
		return err
	}
	if !lifecycleOwned {
		if err := requireWindowsNativeRecoveryOwner(ctx, layout); err != nil {
			return err
		}
	}
	if err := preflightWindowsCarrierCutover(ctx, instance, request.OwnerSID, request.StateRoot); err != nil {
		return err
	}
	var rollbackSource *installsource.Source
	if previous, loadErr := LoadWindowsRuntimeConfigForInstance(instance); loadErr == nil {
		prior := previous.Source
		if request.RollbackIdentity != nil {
			prior = request.RollbackIdentity.Source
		}
		if err := prior.Verify(layout.Binary); err != nil {
			return hostInstallFailure("verify installed Windows rollback identity before reinstall", err)
		}
		rollbackSource = &prior
	} else if !installNotExistOnly(loadErr) {
		return loadErr
	}
	instanceRoot, _ := WindowsInstanceRoot(instance)
	// Lifecycle recovery creates its journal directory. Establish the protected
	// machine root first so a fresh install cannot inherit an unsafe owner/DACL.
	if err := runWindowsInstallPhase(ctx, "prepare Paperboat machine state", func() error { return ensureWindowsMachineDirectory(instanceRoot, request.OwnerSID) }); err != nil {
		return err
	}
	lifecycle, err := newWindowsLifecycleManager(request, layout, true)
	if err != nil {
		return err
	}
	// Recover the durable hostd/updater transaction before touching SCM,
	// binaries, or credentials. A corrupt/stale journal is a fail-closed condition.
	if !lifecycleOwned {
		if err := lifecycle.Recover(ctx); err != nil {
			return err
		}
	}
	// The machine guard is installed, and put back on failure, by replaceWindowsCandidate around this replacement.
	if err := runWindowsInstallPhase(ctx, "register Paperboat command path", func() error { return winenv.EnsureMachinePath(filepath.Dir(layout.Binary)) }); err != nil {
		return err
	}
	if err := runWindowsInstallPhase(ctx, "prepare Paperboat release slots", func() error { return protectWindowsPinDirectory(layout.ReleasesRoot, request.OwnerSID) }); err != nil {
		return err
	}
	if err := runWindowsInstallPhase(ctx, "prepare Paperboat user state", func() error { return ensureWindowsDirectory(request.StateRoot, request.OwnerSID) }); err != nil {
		return err
	}
	if err := runWindowsInstallPhase(ctx, "repair Paperboat user-state permissions", func() error { return repairWindowsTreeACL(request.StateRoot, request.OwnerSID) }); err != nil {
		return err
	}
	pinned, err := ensureWindowsPinnedRuntimeFrom(ctx, layout, request.Source, request.OwnerSID, request.Executable)
	if err != nil {
		return err
	}
	// The pin and the installed slot run in the user's session; a rule per path keeps the firewall dialog away.
	if err := AllowWindowsFirewall(ctx, layout, pinned, layout.Binary); err != nil {
		return err
	}
	tokenPath, _ := WindowsInstanceTokenPath(instance)
	activation, finish := newWindowsActivation(request, layout, instanceRoot, tokenPath, rollbackSource, cutover)
	defer func() { resultErr = withCleanup("Windows activation cleanup failed", resultErr, finish()) }()
	return activation.run(ctx)
}

// windowsActivationOps are the steps installWindows wires into its activation, in one place so a test can check
// that wiring (TestWindowsActivationWiring) without a machine.
var windowsActivationOps = struct {
	prepareOwner   func(context.Context, Request, service.Layout) error
	carrierPresent func(context.Context, string) (bool, error)
	prepareSSH     func(context.Context, Request) error
	prestage       func(ctx context.Context, source, current, rollback string, installSource installsource.Source, ownerSID string, expected *releaseindex.Target) (func(context.Context) error, func() error, error)
	stop           func(context.Context, Request, service.Layout) (func() error, error)
	token          func(path, ownerSID string) error
	pin            func(context.Context, service.Layout, installsource.Source, string) (string, error)
	stageCarrier   func(context.Context, Request) (*carrierUpgrade, error)
	carrier        func(ctx context.Context, request Request, layout service.Layout, upgrade *carrierUpgrade) error
	switchCarrier  func(context.Context, *carrierUpgrade) error
	writeConfig    func(WindowsRuntimeConfig, string) error
	startRoles     func(ctx context.Context, request Request, layout service.Layout, upgradeMode string) error
	awaitHostd     func(ctx context.Context, config WindowsRuntimeConfig) error
}{
	prepareOwner:   prepareSessionOwner,
	carrierPresent: windowsCarrierPresentForSSH,
	prepareSSH: func(ctx context.Context, request Request) error {
		_, err := PrepareWindowsSSHGeneration(ctx, request)
		return err
	},
	prestage:      prepareStagedWindowsBinary,
	stop:          stopWindowsRuntimeForActivation,
	token:         ensureWindowsTokenAt,
	pin:           ensureWindowsPinnedRuntime,
	stageCarrier:  stageWindowsCarrierUpgrade,
	carrier:       activateWindowsCarrier,
	switchCarrier: switchWindowsCarrier,
	writeConfig:   writeWindowsConfigAt,
	startRoles:    installWindowsRoleServices,
	awaitHostd:    awaitWindowsHostdServing,
}

// newWindowsActivation builds installWindows' activation. finish, run on every exit, removes a staged runtime that
// was not published and starts a config worker the activation stopped again.
func newWindowsActivation(request Request, layout service.Layout, instanceRoot, tokenPath string, rollbackSource *installsource.Source, cutover func(context.Context) error) (windowsActivation, func() error) {
	ops := windowsActivationOps
	var upgrade *carrierUpgrade
	var publishRuntime func(context.Context) error
	var discardRuntime, restoreConfigWorker func() error
	finish := func() error {
		if upgrade != nil {
			clear(upgrade.capability)
		}
		var err error
		if discardRuntime != nil {
			err = discardRuntime()
		}
		if restoreConfigWorker != nil {
			if restoreErr := restoreConfigWorker(); restoreErr != nil {
				err = errors.Join(err, hostInstallFailure("restore config worker after activation", restoreErr))
			}
		}
		return err
	}
	return windowsActivation{
		prepareOwner:   func(ctx context.Context) error { return ops.prepareOwner(ctx, request, layout) },
		carrierPresent: func(ctx context.Context) (bool, error) { return ops.carrierPresent(ctx, layout.Instance) },
		prepareSSH: func(ctx context.Context, attempts int) error {
			return prepareWindowsSSHWithinAttempts(ctx, attempts, func(bounded context.Context) error { return ops.prepareSSH(bounded, request) })
		},
		prestage: func(ctx context.Context) error {
			runtimeCurrent, runtimeRollback, _ := windowsRuntimePaths(layout)
			return runWindowsInstallPhase(ctx, "stage verified Paperboat runtime", func() (err error) {
				publishRuntime, discardRuntime, err = ops.prestage(ctx, request.Executable, runtimeCurrent, runtimeRollback, request.Source, request.OwnerSID, nil)
				return err
			})
		},
		stageCarrier: func(ctx context.Context) error {
			return runWindowsInstallPhase(ctx, "start the new carrier as a standby", func() (err error) {
				upgrade, err = ops.stageCarrier(ctx, request)
				return err
			})
		},
		cutover: cutover,
		stop: func(ctx context.Context) (err error) {
			restoreConfigWorker, err = ops.stop(ctx, request, layout)
			return err
		},
		stage: func(ctx context.Context) error {
			if err := runWindowsInstallPhase(ctx, "publish staged Paperboat runtime", func() error { return publishRuntime(ctx) }); err != nil {
				return err
			}
			if err := runWindowsInstallPhase(ctx, "prepare Paperboat host token", func() error { return ops.token(tokenPath, request.OwnerSID) }); err != nil {
				return err
			}
			_, err := ops.pin(ctx, layout, request.Source, request.OwnerSID)
			return err
		},
		carrier: func(ctx context.Context) error {
			return runWindowsInstallPhase(ctx, "activate Paperboat carrier", func() error { return ops.carrier(ctx, request, layout, upgrade) })
		},
		network: func(ctx context.Context) error {
			if upgrade == nil {
				return nil
			}
			return runWindowsInstallPhase(ctx, "move the network to the new carrier", func() error { return ops.switchCarrier(ctx, upgrade) })
		},
		start: func(ctx context.Context) error {
			request.Artifact = RetargetInstallation(request.Artifact, request.Source)
			generation, err := sourceGeneration(request.Source)
			if err != nil {
				return err
			}
			var previous *WindowsRuntimeConfig
			if installed, loadErr := LoadWindowsRuntimeConfigForInstance(layout.Instance); loadErr == nil {
				previous = &installed
			} else if !installNotExistOnly(loadErr) {
				// Without the installed generation there is no handover: the new hostd would bind the address the running
				// one still serves and fail with "address already in use".
				return hostInstallFailure("read the installed runtime configuration before the new hostd generation starts", loadErr)
			}
			hostdSocket, handoverFrom, err := windowsHostdSockets(layout.Instance, request.Source, previous)
			if err != nil {
				return err
			}
			config := WindowsRuntimeConfig{HostdSocket: hostdSocket, HandoverFrom: handoverFrom, SessionOwnerGeneration: generation, Schema: windowsConfigSchema, Instance: layout.Instance, OwnerSID: request.OwnerSID, User: request.User, StateRoot: request.StateRoot, Workspace: request.WorkspaceRoot, ControlURL: request.ControlURL, ListenAddress: request.HelperListenAddress, MachineID: request.UserMachineID, EnrollmentPending: request.EnrollmentPending, TokenFile: tokenPath, InstalledAt: time.Now().UTC(), Artifact: request.Artifact, Source: request.Source, RollbackSource: rollbackSource, RollbackSigned: request.RollbackIdentity != nil && request.RollbackIdentity.Signed}
			if err := runWindowsInstallPhase(ctx, "write Paperboat runtime configuration", func() error { return ops.writeConfig(config, instanceRoot) }); err != nil {
				return err
			}
			// Activation deliberately stopped both services before rotating the runtime
			// slot. Re-apply their SCM definitions so the newly staged image is started;
			// UpgradeReload would treat existing declarations as stable and leave the
			// services stopped.
			if err := runWindowsInstallPhase(ctx, "install Paperboat Windows services", func() error {
				return ops.startRoles(ctx, request, layout, "")
			}); err != nil || upgrade == nil {
				return err
			}
			// The new carrier takes the network next and serves through this generation's worker: it must already
			// serve (design: the new hostd serves, then the network switches). Moving the network while the
			// handed-over worker port was still unbound left the new carrier unreachable (a Windows test VM r5).
			return runWindowsInstallPhase(ctx, "wait for the new hostd generation to serve", func() error {
				return ops.awaitHostd(ctx, config)
			})
		},
	}, finish
}

// windowsActivation is the order of a Windows runtime activation. Everything before cutover leaves the serving
// runtime untouched (the candidate's session owner and OpenSSH generation start while hostd answers); cutover takes
// maintenance and the update gates; from stop to start the host does not answer, so the carrier is replaced inside
// that window too and an update costs one outage. Linux keeps the same order (install_unix.go prepareCutover).
type windowsActivation struct {
	prepareOwner   func(context.Context) error
	carrierPresent func(context.Context) (bool, error)
	prepareSSH     func(ctx context.Context, attempts int) error
	prestage       func(context.Context) error // writes and verifies the runtime beside its slot
	stageCarrier   func(context.Context) error // starts the new carrier generation as a standby
	cutover        func(context.Context) error // nil: nothing serves that needs a drain
	stop           func(context.Context) error
	stage          func(context.Context) error
	carrier        func(context.Context) error
	start          func(context.Context) error
	network        func(context.Context) error // the new carrier takes the network once the roles run
}

// windowsSSHPreparationAttempts bounds the OpenSSH preparation that runs while hostd still serves: a budget expiry
// there gets one more attempt, at no cost to availability, before the activation continues without managed SSH.
const windowsSSHPreparationAttempts = 2

func (a windowsActivation) run(ctx context.Context) error {
	step := func(name string, run func(context.Context) error) error {
		began := time.Now()
		err := run(ctx)
		diagnosticlog.TryInfo("windows activation step", "stage", name, "duration_ms", time.Since(began).Milliseconds(), "failed", err != nil)
		return err
	}
	ssh := func(attempts int) func(context.Context) error {
		return func(ctx context.Context) error { return a.prepareSSH(ctx, attempts) }
	}
	if err := step("owner", a.prepareOwner); err != nil {
		return err
	}
	// The candidate's OpenSSH generation needs a carrier: prepared while hostd serves when one exists, otherwise
	// once the cold carrier below exists, with one attempt (pairing has a bounded elevated bridge).
	present, err := a.carrierPresent(ctx)
	if err != nil {
		return err
	}
	if present {
		if err := step("ssh", ssh(windowsSSHPreparationAttempts)); err != nil {
			return err
		}
	}
	if err := step("prestage", a.prestage); err != nil {
		return err
	}
	if err := step("stage_carrier", a.stageCarrier); err != nil {
		return err
	}
	if a.cutover != nil {
		if err := step("cutover", a.cutover); err != nil {
			return err
		}
	}
	for _, s := range []struct {
		name string
		run  func(context.Context) error
	}{{"stop", a.stop}, {"stage", a.stage}, {"carrier", a.carrier}} {
		if err := step(s.name, s.run); err != nil {
			return err
		}
	}
	if !present {
		if err := step("ssh", ssh(1)); err != nil {
			return err
		}
	}
	if err := step("start", a.start); err != nil {
		return err
	}
	return step("network", a.network)
}

// stopWindowsRuntimeForActivation stops what runs the installed slot. The returned restore starts a config worker
// that was running again; it is nil when there is none.
func stopWindowsRuntimeForActivation(ctx context.Context, request Request, layout service.Layout) (func() error, error) {
	// The optional config worker uses the same executable slots. Preserve its
	// prior running state while releasing its owner-scoped SCM job before rotation.
	configDefinition, err := windowsConfigServiceDefinitionForLayout(layout)
	if err != nil {
		return nil, err
	}
	configInstaller, err := service.NewPending(configDefinition)
	if err != nil {
		return nil, err
	}
	configController := service.WindowsController{}
	configState, err := configController.Inspect(ctx, configInstaller.DefinitionPath())
	if err != nil {
		return nil, hostInstallFailure("inspect config worker before activation", err)
	}
	var restore func() error
	if configState.Registered {
		if configState.Running {
			restore = func() error {
				restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				defer cancel()
				return configController.Start(restoreCtx, configInstaller.DefinitionPath())
			}
		}
		if err := runWindowsInstallPhase(ctx, "stop config worker for activation", func() error {
			return configController.Stop(ctx, configInstaller.DefinitionPath())
		}); err != nil {
			return restore, err
		}
	}
	stop, stale := func() error { return stopWindowsRuntimeServices(ctx, layout.Instance) }, staleWindowsRuntimeProcessPattern
	// A parked hostd (`pb stop`) has no listener to hand over: every generation stops and the candidate parks in its
	// place (install_unix.go stopInstalledHostd).
	if windowsHostdHandover(layout.Instance, request.Source) && !windowsHostdParked(request.StateRoot) {
		// Its hostd and worker keep running, possibly from the slot image (a first installation starts hostd before
		// any carrier pin exists), so the stale sweep leaves them alone.
		stale = staleWindowsHandoverProcessPattern
		// The serving hostd generation keeps running: the new one takes its worker listener over and it finishes its
		// accepted work. Only the services the slot rotation needs stop (neither is on the remote path).
		stop = func() error {
			return stopWindowsServiceNames(ctx, []string{"PaperboatUpdated-" + layout.Instance, "PaperboatLocalDaemon-" + layout.Instance})
		}
	}
	if err := runWindowsInstallPhase(ctx, "stop Paperboat Windows services for activation", stop); err != nil {
		return restore, err
	}
	// Client has no SSH capability, but PaperboatSshd can hold the current
	// runtime open. Release that service before slot rotation; defer its slower
	// firewall/state cleanup until the new runtime services are running. This
	// ownership-checked graceful stop must precede orphan cleanup because the
	// stale-process matcher also recognizes the SSH service wrapper.
	if err := runWindowsInstallPhase(ctx, "release Paperboat OpenSSH service for activation", func() error { return removeWindowsSSHBeforeActivation(ctx, request, layout) }); err != nil {
		return restore, err
	}
	// Service stop only waits for SCM-owned parents. A previous hostd worker or
	// SSH child can outlive its parent after an interrupted activation and keep
	// a runtime listener occupied, causing the fresh owner workload to exit.
	// The elevated activation process is staged under a temporary executable,
	// so terminating the fixed pb.exe image cannot terminate this installer.
	return restore, runWindowsInstallPhase(ctx, "terminate stale Paperboat runtime processes", func() error { return terminateStaleWindowsRuntimeProcesses(ctx, layout.Binary, stale) })
}

// activateWindowsCarrier makes the carrier run the activated source while the runtime is stopped. upgrade, staged
// before the cutover (stageWindowsCarrierUpgrade), becomes the active generation here and takes the network once
// the roles run (switchWindowsCarrier). Without one, a cold machine gets its first carrier, with the original role
// declarations disabled first (a reboot during publication must not launch a second peer identity owner), and an
// existing carrier must already run the activated source.
func activateWindowsCarrier(ctx context.Context, request Request, layout service.Layout, upgrade *carrierUpgrade) error {
	if upgrade != nil {
		return upgrade.activate()
	}
	carrier, err := readCarrierConfigFile(ctx, layout.Instance)
	if installNotExistOnly(err) {
		roles, err := windowsColdRoleInstallers(layout)
		if err != nil {
			return err
		}
		for _, role := range roles {
			if err := (service.WindowsController{}).Disable(ctx, role.DefinitionPath()); err != nil {
				return err
			}
		}
		return prepareCarrierLocked(ctx, request, nil)
	}
	if err != nil {
		return err
	}
	if carrier.Source.SHA256 != request.Source.SHA256 || carrier.Source.Length != request.Source.Length {
		return hostInstallFailure("the carrier of another version was not staged before the cutover", ErrInvalidRequest)
	}
	return EnsureExistingCarrier(ctx, carrier)
}

// switchWindowsCarrier hands the machine's network to upgrade's carrier once the new roles run, and fails the
// activation unless it serves: the previous version can still be restored then.
func switchWindowsCarrier(ctx context.Context, upgrade *carrierUpgrade) error {
	if err := upgrade.switchNetwork(ctx); err != nil {
		return err
	}
	return upgrade.confirmServing(ctx, carrierServingWait)
}

// installUnboundWindowsBinary installs only the administrator-approved bytes
// into the fixed per-user slot. Enrollment later supplies the account-bound
// runtime declaration before hostd or the updater are registered.
func installUnboundWindowsBinary(ctx context.Context, request Request) (resultErr error) {
	if request.Schema != SchemaV1 || request.Platform != "windows" || !request.EnrollmentPending || request.User == "" || !validSID(request.OwnerSID) || !safeAbsolute(request.Executable) || !safeAbsolute(request.StateRoot) || !safeAbsolute(request.WorkspaceRoot) {
		return ErrInvalidRequest
	}
	if err := request.Source.Validate(); err != nil || request.Source.Platform != "windows" || request.Source.Architecture != runtime.GOARCH {
		return hostInstallFailure("source", ErrInvalidRequest, err)
	}
	if err := request.Source.Verify(request.Executable); err != nil {
		return hostInstallFailure("source bytes", ErrInvalidRequest, err)
	}
	if err := runWindowsInstallPhase(ctx, "install Paperboat machine guard", func() error { return installMachineGuard(ctx, request, &machineguard.UnitSet{}) }); err != nil {
		return err
	}
	instance, err := WindowsInstanceForSID(request.OwnerSID)
	if err != nil {
		return err
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return err
	}
	instanceRoot, _ := WindowsInstanceRoot(instance)
	for _, sharedRoot := range []string{WindowsProgramDataRoot(), filepath.Join(WindowsProgramDataRoot(), "users")} {
		if err := ensureWindowsExecutableDirectory(sharedRoot, ""); err != nil {
			return hostInstallFailure("prepare shared Windows install directory", err)
		}
	}
	if err := ensureWindowsMachineDirectory(instanceRoot, request.OwnerSID); err != nil {
		return hostInstallFailure("prepare awaiting-enrollment instance root", err)
	}
	if err := ensureWindowsExecutableDirectory(filepath.Dir(layout.Binary), request.OwnerSID); err != nil {
		return hostInstallFailure("prepare awaiting-enrollment binary directory", err)
	}
	if err := ensureWindowsExecutableDirectory(layout.ReleasesRoot, request.OwnerSID); err != nil {
		return hostInstallFailure("prepare awaiting-enrollment releases directory", err)
	}
	pendingPinned, err := WindowsPinnedSourcePath(layout, request.Source)
	if err != nil {
		return err
	}
	newInstaller := func() (*service.Installer, error) {
		return pendingWindowsDaemonInstaller(layout, pendingPinned)
	}
	var installer *service.Installer
	var rollbackSource *installsource.Source
	if existing, loadErr := LoadWindowsRuntimeConfigForInstance(instance); loadErr == nil {
		if !existing.EnrollmentPending || existing.OwnerSID != request.OwnerSID {
			return hostInstallFailure("enrolled installation requires its persisted runtime declaration", ErrInvalidRequest)
		}
		installer, err = newInstaller()
		if err != nil {
			return err
		}
		if err := (service.WindowsController{}).Stop(ctx, installer.DefinitionPath()); err != nil {
			return err
		}
		prior := existing.Source
		rollbackSource = &prior
	} else if !installNotExistOnly(loadErr) {
		return loadErr
	}
	if err := winenv.EnsureMachinePath(filepath.Dir(layout.Binary)); err != nil {
		return hostInstallFailure("register Paperboat command path", err)
	}
	if err := ensureWindowsDirectory(request.StateRoot, request.OwnerSID); err != nil {
		return err
	}
	// Setup may create the owner-scoped SSH wrapper before enrollment. Release
	// its executable before rotating CLI slots, preserving the existing keys.
	sshConfig, err := windowsOpenSSHConfig(layout, request.OwnerSID)
	if err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	sshService, serviceErr := manager.OpenService(sshConfig.ServiceName)
	disconnectErr := manager.Disconnect()
	if serviceErr == nil {
		if err := hostInstallFailure("SSH service probe cleanup failed", disconnectErr, sshService.Close()); err != nil {
			return err
		}
		if err := removePaperboatSSHService(ctx, sshConfig); err != nil {
			return err
		}
		defer func() {
			restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			defer cancel()
			_, restoreErr := setupPaperboatSSH(restoreCtx, sshConfig)
			if restoreErr != nil {
				resultErr = errors.Join(resultErr, hostInstallFailure("restore Paperboat OpenSSH after CLI installation", restoreErr))
			}
		}()
	} else if !errors.Is(serviceErr, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return hostInstallFailure("SSH service probe failed", serviceErr, disconnectErr)
	}
	if disconnectErr != nil {
		return disconnectErr
	}
	if err := stageWindowsBinary(ctx, request.Executable, layout.Binary, layout.BinaryRollback, request.Source, request.OwnerSID, nil); err != nil {
		return err
	}
	if _, err := ensureWindowsPinnedRuntime(ctx, layout, request.Source, request.OwnerSID); err != nil {
		return err
	}
	if installer == nil {
		installer, err = newInstaller()
		if err != nil {
			return err
		}
	}
	tokenPath, _ := WindowsInstanceTokenPath(instance)
	if err := ensureWindowsTokenAt(tokenPath, request.OwnerSID); err != nil {
		return err
	}
	// The artifact descriptor is what signed recovery authorizes against: without it a failed first install
	// cannot restore anything (Windows test machine 2026-11-10: TUF target descriptor invalid).
	request.Artifact = RetargetInstallation(request.Artifact, request.Source)
	hostdSocket, _, err := windowsHostdSockets(instance, request.Source, nil)
	if err != nil {
		return err
	}
	config := WindowsRuntimeConfig{HostdSocket: hostdSocket, Schema: windowsConfigSchema, Instance: instance, OwnerSID: request.OwnerSID, User: request.User, StateRoot: request.StateRoot, Workspace: request.WorkspaceRoot, ControlURL: request.ControlURL, ListenAddress: runtimeport.Primary, EnrollmentPending: true, TokenFile: tokenPath, InstalledAt: time.Now().UTC(), Artifact: request.Artifact, Source: request.Source, RollbackSource: rollbackSource}
	if err := writeWindowsConfigAt(config, instanceRoot); err != nil {
		return err
	}
	return installer.Install(ctx)
}

// runWindowsInstallPhase turns an uninterruptible Windows filesystem or SCM
// call into a named, bounded bridge result. When invoked through the elevated
// bridge, the child exits after a timeout, so a still-blocked worker cannot
// remain alive after the installer has received its deterministic failure.
// Normal callers get the same phase identity for ordinary errors.
func runWindowsInstallPhase(ctx context.Context, phase string, operation func() error) error {
	if ctx == nil || operation == nil {
		return ErrInvalidRequest
	}
	result := make(chan error, 1)
	began := time.Now()
	go func() {
		err := operation()
		// Phase timings are the Windows update timeline (W21): which step holds the host down.
		diagnosticlog.TryInfo("windows install phase", "stage", strings.ReplaceAll(phase, " ", "_"), "duration_ms", time.Since(began).Milliseconds(), "failed", err != nil)
		result <- err
	}()
	return awaitWindowsInstallPhase(ctx, phase, result)
}

// awaitWindowsInstallPhase is a phase's outcome. A phase that finished as the context ended finished: reporting it
// canceled aborted the update.
func awaitWindowsInstallPhase(ctx context.Context, phase string, result <-chan error) error {
	finished := func(err error) error {
		if err != nil {
			return hostInstallFailure(windowsInstallPhaseMessage(phase), err)
		}
		return nil
	}
	select {
	case err := <-result:
		return finished(err)
	case <-ctx.Done():
		select {
		case err := <-result:
			return finished(err)
		default:
			return hostInstallFailure(windowsInstallPhaseMessage(phase), ctx.Err(), context.Cause(ctx))
		}
	}
}

func windowsOpenSSHConfig(layout service.Layout, ownerSID string) (windowsopenssh.Config, error) {
	config := windowsopenssh.DefaultConfig(nil)
	config.OwnerSID = ownerSID
	image, err := installedWindowsPinnedRuntime(layout)
	if err != nil {
		if !installNotExistOnly(err) {
			return windowsopenssh.Config{}, err
		}
		image = layout.Binary
	}
	config.ServiceExecutable = image
	config.ServiceName = "PaperboatSshd-" + layout.Instance
	config.ServiceSID = windowsopenssh.ServiceSID(config.ServiceName)
	instanceRoot, err := WindowsInstanceRoot(layout.Instance)
	if err != nil {
		return windowsopenssh.Config{}, err
	}
	config.StateRoot = filepath.Join(instanceRoot, "ssh")
	// Each enrolled OS user needs a distinct loopback listener. The 96-bit
	// instance already derives from the immutable SID; use its first two hash
	// bytes to select a stable unprivileged port in the dynamic range.
	if digest, err := hex.DecodeString(strings.TrimPrefix(layout.Instance, "u")); err == nil && len(digest) >= 2 {
		config.Port = uint16(40000 + (uint32(digest[0])<<8|uint32(digest[1]))%20000)
	}
	if existing, imageErr := windowsopenssh.OwnedServiceExecutable(config); imageErr == nil {
		relative, relativeErr := filepath.Rel(filepath.Join(layout.ReleasesRoot, "versions"), existing)
		parts := strings.Split(relative, string(filepath.Separator))
		pinned := relativeErr == nil && len(parts) == 2 && parts[0] != ".." && parts[0] != "." && parts[1] == "pb.exe"
		if strings.EqualFold(existing, layout.Binary) || pinned {
			config.ServiceExecutable = existing
		} else {
			return windowsopenssh.Config{}, service.ErrInvalidDefinition
		}
	} else if !errors.Is(imageErr, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return windowsopenssh.Config{}, imageErr
	}
	return config, nil
}

func windowsLocalDaemonLockPath(stateRoot string) (string, error) {
	if !safeAbsolute(stateRoot) {
		return "", ErrInvalidRequest
	}
	return filepath.Join(filepath.Dir(stateRoot), "state", "daemon.lock"), nil
}

func waitWindowsLocalDaemonReady(ctx context.Context, ownerSID, stateRoot string) error {
	lockPath, err := windowsLocalDaemonLockPath(stateRoot)
	if err != nil {
		return err
	}
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for {
		running, probeErr := localdaemon.WindowsOwnerServiceRunning(lockPath, ownerSID)
		if probeErr == nil && running {
			return nil
		}
		if probeErr != nil {
			lastErr = probeErr
		} else {
			lastErr = fmt.Errorf("the local daemon is not running: no live process is recorded in %s", lockPath)
		}
		select {
		case <-ctx.Done():
			return hostInstallFailure("Paperboat local daemon service readiness canceled", lastErr, ctx.Err(), context.Cause(ctx))
		case <-deadline.C:
			return hostInstallFailure("Paperboat local daemon service did not become ready", lastErr, context.DeadlineExceeded)
		case <-tick.C:
		}
	}
}

// prepareWindowsLocalDaemonMigration stops the exact owner-scoped ONLOGON task
// and its process without deleting the task. The task remains the rollback
// point until the replacement SCM service has started successfully.
func prepareWindowsLocalDaemonMigration(ctx context.Context, ownerSID, stateRoot string) error {
	lockPath, err := windowsLocalDaemonLockPath(stateRoot)
	if err != nil {
		return err
	}
	if err := localdaemon.StopWindowsLegacyTask(ctx, ownerSID); err != nil {
		return err
	}
	installed, err := localdaemon.WindowsLocalDaemonServiceInstalled(ownerSID)
	if err != nil {
		return err
	}
	active, err := localdaemon.WindowsLocalDaemonServiceActive(ownerSID)
	if err != nil {
		return err
	}
	if installed && active {
		return nil
	}
	return localdaemon.StopWindowsLegacyService(ctx, lockPath, ownerSID)
}

func prepareWindowsLocalDaemonMigrationAndState(ctx context.Context, ownerSID, stateRoot string) error {
	migrationErr := prepareWindowsLocalDaemonMigration(ctx, ownerSID, stateRoot)
	stateErr := PrepareWindowsLocalDaemonState(stateRoot, ownerSID)
	// A stale lock DACL can make the first legacy-process probe fail after its
	// SCM parent is already stopped. Repair the exact owner state, then retry
	// the idempotent migration before any service is started.
	if migrationErr != nil && stateErr == nil {
		migrationErr = prepareWindowsLocalDaemonMigration(ctx, ownerSID, stateRoot)
	}
	return errors.Join(migrationErr, stateErr)
}

// EnsureWindowsLocalDaemonService starts the account's LocalDaemon SCM service and
// waits until it is ready. It is idempotent. With create (pb service install) a
// missing service is registered first; without it (the updater) a missing service
// stays missing, because pb service uninstall removed it on purpose.
func EnsureWindowsLocalDaemonService(ctx context.Context, ownerSID string, create bool) (resultErr error) {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	unlock, err := lockWindowsLocalDaemonMigration(ctx)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("Windows installation cleanup failed", resultErr, unlock()) }()
	instance, err := WindowsInstanceForSID(ownerSID)
	if err != nil {
		return err
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return err
	}
	// Recover hostd/updater before touching the legacy LocalDaemon service or
	// its state. The updater may invoke this migration during startup, so a
	// stale lifecycle journal must remain a fail-closed boundary here too.
	preflight, err := newWindowsLifecycleManager(Request{Platform: "windows"}, layout, true)
	if err != nil {
		return err
	}
	if err := preflight.Recover(ctx); err != nil {
		return err
	}
	config, err := LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		return err
	}
	if err := prepareWindowsLocalDaemonMigrationAndState(ctx, config.OwnerSID, config.StateRoot); err != nil {
		return hostInstallFailure("migrate Paperboat local daemon task", err)
	}
	installed, err := localdaemon.WindowsLocalDaemonServiceInstalled(ownerSID)
	if err != nil {
		return err
	}
	var install func(context.Context) error
	if create {
		install = func(installCtx context.Context) error {
			executable, err := windowsRoleRuntime(layout, service.DaemonKind)
			if err != nil {
				return err
			}
			installer, err := service.New(service.Config{
				Platform: "windows", Kind: service.DaemonKind, Instance: instance, ConfigRoot: filepath.Dir(layout.UpdateStateRoot),
				Executable: executable, User: "Paperboat", Group: "Paperboat",
				Arguments: []string{"daemon", "__runtime-local-daemon", "--instance", instance}, Controller: service.WindowsController{},
			})
			if err != nil {
				return err
			}
			return installer.Install(installCtx)
		}
	}
	// The stable SCM definition already owns the canonical executable. An
	// idempotent readiness repair must start it, not run Installer.Install:
	// Windows upgrades deliberately stop an existing service before applying
	// its definition, which can kill the process another migration just made
	// ready.
	if err := activateLocalDaemon(ctx, localDaemonActivation{
		Installed: installed,
		Start: func(startCtx context.Context) error {
			return localdaemon.StartWindowsOwnerService(startCtx, config.OwnerSID)
		},
		Install: install,
		WaitReady: func(waitCtx context.Context) error {
			return waitWindowsLocalDaemonReady(waitCtx, config.OwnerSID, config.StateRoot)
		},
	}); err != nil {
		return err
	}
	return localdaemon.RemoveWindowsLegacyTask(ctx, config.OwnerSID)
}

// WindowsLocalDaemonServiceReady proves that the canonical LocalDaemon SCM
// service and its enrolled-owner endpoint are already ready. Updated uses this
// read-only check to avoid reacquiring the migration mutex while an installer
// that already completed the migration is waiting for updater readiness.
func WindowsLocalDaemonServiceReady(ownerSID, stateRoot string) bool {
	if !validSID(ownerSID) || !safeAbsolute(stateRoot) {
		return false
	}
	instance, err := WindowsInstanceForSID(ownerSID)
	if err != nil {
		return false
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return false
	}
	installer, err := service.New(service.Config{
		Platform: "windows", Kind: service.DaemonKind, Instance: instance, ConfigRoot: filepath.Dir(layout.UpdateStateRoot),
		Executable: windowsPinnedRuntimeOrInvalid(layout), User: "Paperboat", Group: "Paperboat",
		Arguments: []string{"daemon", "__runtime-local-daemon", "--instance", instance}, Controller: service.WindowsController{},
	})
	if err != nil {
		return false
	}
	status, err := (service.WindowsController{}).Inspect(context.Background(), installer.DefinitionPath())
	return err == nil && status.Registered && status.Running && status.Ready
}

// WindowsAutomaticUpdateEligible reports a machine the automatic updater may act on (user decision 2026-12-07): hostd
// is not parked by its owner (`pb stop`) and the owner's local daemon service is registered, running and not Disabled.
func WindowsAutomaticUpdateEligible(ownerSID, stateRoot string) bool {
	if windowsHostdParked(stateRoot) || !validSID(ownerSID) || !safeAbsolute(stateRoot) {
		return false
	}
	instance, err := WindowsInstanceForSID(ownerSID)
	if err != nil {
		return false
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return false
	}
	installer, err := service.New(service.Config{
		Platform: "windows", Kind: service.DaemonKind, Instance: instance, ConfigRoot: filepath.Dir(layout.UpdateStateRoot),
		Executable: windowsPinnedRuntimeOrInvalid(layout), User: "Paperboat", Group: "Paperboat",
		Arguments: []string{"daemon", "__runtime-local-daemon", "--instance", instance}, Controller: service.WindowsController{},
	})
	if err != nil {
		return false
	}
	status, err := (service.WindowsController{}).Inspect(context.Background(), installer.DefinitionPath())
	return err == nil && status.Registered && status.Running && status.Enabled
}

// The activator and the newly restarted updater can both observe a committed
// activation journal. Serialize their idempotent service migration so one
// caller cannot stop an SCM service while the other is waiting for readiness.
func lockWindowsLocalDaemonMigration(ctx context.Context) (func() error, error) {
	return lockWindowsLocalDaemonMigrationNamed(ctx, `Global\PaperboatLocalDaemonMigration`)
}

func lockWindowsLocalDaemonMigrationNamed(ctx context.Context, mutexName string) (func() error, error) {
	if ctx == nil {
		return nil, ErrInvalidRequest
	}
	name, err := windows.UTF16PtrFromString(mutexName)
	if err != nil {
		return nil, err
	}
	// Let Windows assign the caller's valid default owner. Access remains limited
	// to SYSTEM and administrators; assigning SYSTEM as owner rejects elevated
	// user tokens before the migration lock can be acquired.
	descriptor, err := windows.SecurityDescriptorFromString(`D:P(A;;GA;;;SY)(A;;GA;;;BA)`)
	if err != nil {
		return nil, err
	}
	attributes := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: descriptor,
	}
	handle, err := windows.CreateMutex(&attributes, false, name)
	runtime.KeepAlive(descriptor)
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if handle != 0 {
			err = hostInstallFailure("Windows installation lock cleanup failed", err, windows.CloseHandle(handle))
		}
		return nil, err
	}
	if handle == 0 {
		return nil, ErrInvalidRequest
	}
	// Windows mutex ownership is an OS-thread property. Keep acquisition and
	// the caller's deferred release on that same thread across Go scheduling.
	runtime.LockOSThread()
	acquired := false
	defer func() {
		if !acquired {
			runtime.UnlockOSThread()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return nil, hostInstallFailure("Windows installation lock acquisition failed", err, context.Cause(ctx), windows.CloseHandle(handle))
		}
		state, waitErr := windows.WaitForSingleObject(handle, 100)
		if waitErr != nil {
			return nil, hostInstallFailure("Windows installation lock wait failed", waitErr, windows.CloseHandle(handle))
		}
		if state == windows.WAIT_OBJECT_0 || state == windows.WAIT_ABANDONED {
			acquired = true
			return func() error {
				defer runtime.UnlockOSThread()
				return hostInstallFailure("Windows installation lock cleanup failed", windows.ReleaseMutex(handle), windows.CloseHandle(handle))
			}, nil
		}
		if state != uint32(windows.WAIT_TIMEOUT) {
			return nil, hostInstallFailure("invalid Windows installation lock state", ErrInvalidRequest, windows.CloseHandle(handle))
		}
	}
}

// removeWindowsSSHBeforeActivation releases the old runtime image before any
// slot rotation. The service is removed only after its ownership check passes.
// Client completes its Paperboat-owned SSH state cleanup after its new runtime
// is online; Host recreates the owned service after the new runtime is active.
// Cold cutover is permitted only while every original peer-owning native role
// is stopped. This runs before lifecycle recovery can restore a prior worker.
func preflightWindowsCarrierCutover(ctx context.Context, instance, ownerSID, stateRoot string) error {
	present, err := windowsCarrierPresentForSSH(ctx, instance)
	if err != nil {
		return err
	}
	if present {
		carrier, err := ReadCarrierConfig(ctx, instance)
		if err != nil {
			return err
		}
		return EnsureExistingCarrier(ctx, carrier)
	}
	lockPath, err := windowsLocalDaemonLockPath(stateRoot)
	if err != nil {
		return err
	}
	running, err := localdaemon.WindowsOwnerServiceRunning(lockPath, ownerSID)
	if err != nil {
		return err
	}
	if running {
		return ErrLegacyCarrierRunning
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	hostds, err := windowsHostdGenerationNames(ctx, instance)
	if err != nil {
		return err
	}
	for _, name := range append(hostds, "PaperboatUpdated-"+instance, "PaperboatLocalDaemon-"+instance, "PaperboatRuntimeConfig-"+instance, "PaperboatHost-"+instance) {
		current, err := manager.OpenService(name)
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			continue
		}
		if err != nil {
			return err
		}
		status, queryErr := current.Query()
		closeErr := current.Close()
		if err := errors.Join(queryErr, closeErr); err != nil {
			return err
		}
		if status.State != svc.Stopped {
			return ErrLegacyCarrierRunning
		}
	}
	return nil
}

func removeWindowsSSHBeforeActivation(ctx context.Context, request Request, layout service.Layout) error {
	present, err := windowsCarrierPresentForSSH(ctx, layout.Instance)
	if err != nil {
		return err
	}
	if present {
		carrier, err := ReadCarrierConfig(ctx, layout.Instance)
		if err != nil {
			return err
		}
		return EnsureExistingCarrier(ctx, carrier)
	}
	config, err := windowsOpenSSHConfig(layout, request.OwnerSID)
	if err != nil {
		return err
	}
	return removePaperboatSSHService(ctx, config)
}

func installWindowsSSHAfterActivation(ctx context.Context, request Request, layout service.Layout) error {
	carrier, err := windowsCarrierPresentForSSH(ctx, layout.Instance)
	if err != nil {
		return err
	}
	if carrier {
		return prepareWindowsSSHGenerationWithin(ctx, request)
	}

	config, err := windowsOpenSSHConfig(layout, request.OwnerSID)
	if err != nil {
		return err
	}
	pinned, err := installedWindowsPinnedRuntime(layout)
	if err != nil {
		return err
	}
	config.ServiceExecutable = pinned
	return prepareWindowsSSHWithin(ctx, func(bounded context.Context) error {
		_, err := setupPaperboatSSH(bounded, config)
		return err
	})
}

func prepareWindowsSSHGenerationWithin(ctx context.Context, request Request) error {
	return prepareWindowsSSHWithin(ctx, func(bounded context.Context) error {
		_, err := PrepareWindowsSSHGeneration(bounded, request)
		return err
	})
}

// PrepareWindowsSSHGeneration prepares the verified candidate before feature
// startup, independently of installation metadata commit. Existing wrappers
// and their accepted SSH processes remain alive until carrier retirement.
func PrepareWindowsSSHGeneration(ctx context.Context, request Request) (windowsopenssh.GenerationDescriptor, error) {
	if ctx == nil || request.Source.Validate() != nil || request.Source.Platform != "windows" || request.Source.Architecture != runtime.GOARCH || request.EnrollmentPending {
		return windowsopenssh.GenerationDescriptor{}, ErrInvalidRequest
	}
	allowed, err := checkAdministrator()
	if err != nil {
		return windowsopenssh.GenerationDescriptor{}, err
	}
	if !allowed {
		return windowsopenssh.GenerationDescriptor{}, ErrNotPrivileged
	}
	layout, err := service.WindowsUserLayout(request.OwnerSID)
	if err != nil {
		return windowsopenssh.GenerationDescriptor{}, err
	}
	pinned, err := ensureWindowsPinnedRuntimeFrom(ctx, layout, request.Source, request.OwnerSID, request.Executable)
	if err != nil {
		return windowsopenssh.GenerationDescriptor{}, err
	}
	config, err := windowsOpenSSHConfig(layout, request.OwnerSID)
	if err != nil {
		return windowsopenssh.GenerationDescriptor{}, err
	}
	// Initial enrollment needs verified shared SSH state, but only generation
	// wrappers may activate it. Leave an existing original wrapper and its
	// accepted children untouched until carrier retirement.
	if _, err := windowsopenssh.OwnedServiceExecutable(config); errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		if _, err := windowsopenssh.PrepareSharedState(ctx, config); err != nil {
			return windowsopenssh.GenerationDescriptor{}, err
		}
	} else if err != nil {
		return windowsopenssh.GenerationDescriptor{}, err
	} else if _, err := windowsopenssh.EnsureHostKey(ctx, config); err != nil {
		// Repair of an installation whose host key files were deleted: recreate them as install does.
		return windowsopenssh.GenerationDescriptor{}, err
	}
	return windowsopenssh.PrepareGeneration(ctx, windowsopenssh.GenerationRequest{OwnerSID: request.OwnerSID, Source: request.Source, Executable: pinned})
}

func windowsCarrierPresentForSSH(ctx context.Context, instance string) (bool, error) {
	_, err := ReadCarrierConfig(ctx, instance)
	if err == nil {
		return true, nil
	}
	if !installNotExistOnly(err) {
		return false, err
	}
	// No active descriptor is absence only when no carrier generation is left either. A damaged current carrier
	// fails closed.
	generations, err := filepath.Glob(carrierGenerationPath(instance, "*"))
	if err != nil {
		return false, err
	}
	if len(generations) != 0 {
		return false, ErrInvalidRequest
	}
	return false, nil
}

// cleanupWindowsSSHAfterRuntimeFailure rolls back only the service registration
// for a host installation. The host key inventory is the identity used by the
// managed-SSH operation and must survive a failed runtime activation so an
// exact retry can replay its immutable operation. Client installations have
// no managed-SSH authority and may remove their complete owned state.
func cleanupWindowsSSHAfterRuntimeFailure(ctx context.Context, request Request, layout service.Layout) error {
	present, err := windowsCarrierPresentForSSH(ctx, layout.Instance)
	if err != nil {
		return err
	}
	if present {
		return nil
	}
	config, err := windowsOpenSSHConfig(layout, request.OwnerSID)
	if err != nil {
		return err
	}
	return removePaperboatSSHService(ctx, config)
}

func Commit(request Request) error {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	if err := Validate(request, 0); err != nil {
		return err
	}
	instance, err := WindowsInstanceForSID(request.OwnerSID)
	if err != nil {
		return err
	}
	config, err := LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		if installNotExistOnly(err) {
			exists, probeErr := windowsRuntimeServiceExists(instance)
			if probeErr != nil {
				return hostInstallFailure("Windows runtime service inspection failed", err, probeErr)
			}
			if !exists {
				return ErrNotInstalled
			}
		}
		return err
	}
	if config.OwnerSID != request.OwnerSID || config.MachineID != request.UserMachineID || !sameCommittedArtifact(config.Source, request.Source) {
		return ErrInvalidRequest
	}
	config.Committed = true
	instanceRoot, err := WindowsInstanceRoot(instance)
	if err != nil {
		return err
	}
	if err := writeWindowsConfigAt(config, instanceRoot); err != nil {
		return err
	}
	token, err := os.ReadFile(config.TokenFile)
	if err != nil {
		return err
	}
	defer clear(token)
	client, err := hostdproto.NewClient(config.HostdSocket, token, 5*time.Second, config.OwnerSID)
	if err != nil {
		return err
	}
	return completeMaintenanceRetrying(completeMaintenanceBudget, completeMaintenanceGap, client.CompleteMaintenance)
}

// EnsureCommittedWindowsHostdReady checks the enrolled-owner workload after
// the final config write. SCM can report a successful service start before its
// child exits; the local daemon's readiness does not cover hostd or presence.
func EnsureCommittedWindowsHostdReady(ctx context.Context, request Request) error {
	if ctx == nil || !isAdministrator() {
		return ErrNotPrivileged
	}
	instance, err := WindowsInstanceForSID(request.OwnerSID)
	if err != nil {
		return err
	}
	config, err := LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		return err
	}
	if !config.Committed || config.MachineID != request.UserMachineID || config.ListenAddress != request.HelperListenAddress || config.EnrollmentPending != request.EnrollmentPending {
		return ErrInvalidRequest
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return err
	}
	hostd, _, _, err := windowsRoleInstallers(layout, false)
	if err != nil {
		return err
	}
	// The answering hostd must run the installed version: the previous generation answers the same address until
	// its handover ends.
	probe, err := service.NewHTTPVersionReadinessProbe("http://"+config.ListenAddress+"/healthz", config.Source.Version)
	if err != nil {
		return err
	}
	serving := func(ctx context.Context) error {
		return errors.Join(probe(ctx), windowsHostdServing(config.HostdSocket, config.TokenFile, config.OwnerSID))
	}
	if windowsHostdParked(config.StateRoot) {
		serving = func(context.Context) error { return nil } // parked: no healthz and no worker; running and stable is ready
	}
	controller := service.WindowsController{}
	readyCtx, cancel := context.WithTimeout(ctx, elevation.ReadinessHostdWindow)
	defer cancel()
	var healthySince time.Time
	restarted := false
	var lastErr error
	var probes probeErrors
	for {
		status, inspectErr := controller.Inspect(readyCtx, hostd.DefinitionPath())
		if inspectErr != nil {
			return hostInstallFailure("inspect Paperboat host service", lastErr, inspectErr)
		}
		if !status.Registered || !status.Enabled && !status.Running { // the owner may have set a running hostd Disabled (S10)
			return hostInstallFailure("Paperboat host service is not registered and enabled", ErrInvalidRequest, lastErr)
		}
		if !status.Running {
			healthySince = time.Time{}
			if restarted {
				return hostInstallFailure("Paperboat host service exited after restart; inspect its owner startup log", ErrInvalidRequest, lastErr)
			}
			if err := controller.Start(readyCtx, hostd.DefinitionPath()); err != nil {
				return hostInstallFailure("restart Paperboat host service after first launch exited", lastErr, err)
			}
			restarted = true
		} else if err := serving(readyCtx); err == nil {
			if healthySince.IsZero() {
				healthySince = time.Now()
			} else if time.Since(healthySince) >= windowsHostdStableWindow {
				return waitWindowsLocalDaemonVersion(ctx, request)
			}
		} else {
			healthySince = time.Time{}
			lastErr = err
			probes.note(err)
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-readyCtx.Done():
			timer.Stop()
			return hostInstallFailure("Paperboat host service health check did not stabilize", errors.Join(readyCtx.Err(), context.Cause(readyCtx), probes.err(), windowsHostdServing(config.HostdSocket, config.TokenFile, config.OwnerSID)))
		case <-timer.C:
		}
	}
}

// windowsHostdStableWindow is how long the new hostd must keep serving: past the service manager's first-failure
// restart delay, so a hostd that crashes and is restarted is not caught between runs and counted as healthy.
var windowsHostdStableWindow = 12 * time.Second

// awaitWindowsHostdServing waits, for at most a minute, until the new hostd generation serves: its worker reports
// active with a heartbeat (windowsHostdServing), it keeps doing so for windowsHostdStableWindow, and the local health
// endpoint is answered by the installed version (the previous generation answers it during the handover).
func awaitWindowsHostdServing(ctx context.Context, config WindowsRuntimeConfig) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	probe, err := service.NewHTTPVersionReadinessProbe("http://"+config.ListenAddress+"/healthz", config.Source.Version)
	if err != nil {
		return hostInstallFailure("the new hostd generation did not start serving", err)
	}
	if windowsHostdParked(config.StateRoot) {
		return nil // parked (`pb stop`): no worker and no healthz; startRoles already waited for its service to run
	}
	var healthySince time.Time
	for {
		err := errors.Join(windowsHostdServing(config.HostdSocket, config.TokenFile, config.OwnerSID), probe(ctx))
		if err == nil {
			if healthySince.IsZero() {
				healthySince = time.Now()
			} else if time.Since(healthySince) >= windowsHostdStableWindow {
				return nil
			}
		} else {
			healthySince = time.Time{}
		}
		select {
		case <-ctx.Done():
			return hostInstallFailure("the new hostd generation did not start serving", err, ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// windowsHostdServing is nil once socket's hostd has an activated worker with a heartbeat, and otherwise says how
// far its start got (hostdStartPhase). In a handover the previous generation's worker answers the shared health
// address until the new one has taken it, so health alone does not prove the new generation serves.
func windowsHostdServing(socket, tokenFile, ownerSID string) error {
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return fmt.Errorf("host service start phase: its token could not be read: %w", err)
	}
	defer clear(token)
	client, err := hostdproto.NewClient(socket, token, 3*time.Second, ownerSID)
	if err != nil {
		return fmt.Errorf("host service start phase: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	status, err := client.Active(ctx)
	if err == nil && status.State == hostdproto.StateActive && status.LastHeartbeatUnixMilli != 0 {
		return nil
	}
	return hostdStartPhase(status, err, time.Now())
}

func windowsRuntimeServiceExists(instance string) (exists bool, resultErr error) {
	if !validWindowsInstance(instance) {
		return false, ErrInvalidRequest
	}
	manager, err := mgr.Connect()
	if err != nil {
		return false, err
	}
	defer func() {
		resultErr = withCleanup("Windows runtime service probe cleanup failed", resultErr, manager.Disconnect())
	}()
	hostds, err := windowsHostdGenerationNames(context.Background(), instance)
	if err != nil {
		return false, err
	}
	for _, name := range append(hostds, "PaperboatUpdated-"+instance, "PaperboatLocalDaemon-"+instance) {
		current, err := manager.OpenService(name)
		if err == nil {
			return true, current.Close()
		}
		if err != windows.ERROR_SERVICE_DOES_NOT_EXIST {
			return false, err
		}
	}
	return false, nil
}

// stopWindowsRuntimeServices stops every hostd generation, the updater and the local daemon of the account.
func stopWindowsRuntimeServices(ctx context.Context, instance string) error {
	if !validWindowsInstance(instance) {
		return ErrInvalidRequest
	}
	hostds, err := windowsHostdGenerationNames(ctx, instance)
	if err != nil {
		return err
	}
	return stopWindowsServiceNames(ctx, append(hostds, "PaperboatUpdated-"+instance, "PaperboatLocalDaemon-"+instance))
}

// windowsHostdParked reports the owner-stopped flag (`pb stop`) that parks every hostd generation (worker_windows.go
// runOwnerHostd): a parked hostd serves only its lifecycle pipe, no healthz and no worker.
func windowsHostdParked(stateRoot string) bool {
	return stateRoot != "" && hostdproto.OwnerStoppedAt(filepath.Join(stateRoot, "hostd", hostdproto.OwnerStoppedFile))
}

// WindowsHostdParked is windowsHostdParked for the unprivileged install's same-version check.
func WindowsHostdParked(stateRoot string) bool { return windowsHostdParked(stateRoot) }

// windowsHostdHandover reports an installation of source over another configured hostd generation: the new hostd
// takes the worker's listener over while the old one finishes its accepted work (install_unix.go hostdHandover).
func windowsHostdHandover(instance string, source installsource.Source) bool {
	installed, err := LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		return false
	}
	socket, _, err := windowsHostdSockets(instance, source, nil)
	return err == nil && installed.HostdSocket != socket
}

// installedWindowsHostdGeneration is the installed source's hostd generation, or absentGeneration with none.
func installedWindowsHostdGeneration(instance string) string {
	config, err := LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		return absentGeneration
	}
	return sourceGenerationOrAbsent(config.Source)
}

func sourceGenerationOrAbsent(source installsource.Source) string {
	generation, err := sourceGeneration(source)
	if err != nil {
		return absentGeneration
	}
	return generation
}

// windowsHostdGenerationNames lists the account's hostd generation services (registered or declared).
func windowsHostdGenerationNames(ctx context.Context, instance string) ([]string, error) {
	inventory, err := windowsGenerationServiceInventory(ctx, instance)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range inventory {
		if strings.HasPrefix(strings.ToLower(name), "paperboathostd-") {
			names = append(names, name)
		}
	}
	return names, nil
}

func stopWindowsServices(ctx context.Context, instance string, bases ...string) error {
	if !validWindowsInstance(instance) {
		return ErrInvalidRequest
	}
	names := make([]string, 0, len(bases))
	for _, base := range bases {
		names = append(names, base+"-"+instance)
	}
	return stopWindowsServiceNames(ctx, names)
}

// stopWindowsServiceNames stops each named service that exists and waits until it has stopped.
func stopWindowsServiceNames(ctx context.Context, names []string) (resultErr error) {
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, manager.Disconnect())
	}()
	for _, name := range names {
		current, openErr := manager.OpenService(name)
		if errors.Is(openErr, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			continue
		}
		if openErr != nil {
			return openErr
		}
		for {
			status, queryErr := current.Query()
			if queryErr != nil {
				return hostInstallFailure("querying Windows service failed", queryErr, current.Close())
			}
			if status.State == svc.Stopped {
				break
			}
			if status.State != svc.StopPending {
				// A start-pending service refuses the stop: it is sent again on the next turn.
				_, controlErr := current.Control(svc.Stop)
				if controlErr != nil && !errors.Is(controlErr, windows.ERROR_SERVICE_NOT_ACTIVE) && !errors.Is(controlErr, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) && !errors.Is(controlErr, windows.ERROR_SERVICE_REQUEST_TIMEOUT) {
					return hostInstallFailure("stopping Windows service failed", controlErr, current.Close())
				}
			}
			select {
			case <-ctx.Done():
				return hostInstallFailure("Windows service stop canceled", ctx.Err(), context.Cause(ctx), current.Close())
			case <-time.After(100 * time.Millisecond):
			}
		}
		if err := current.Close(); err != nil {
			return err
		}
	}
	return nil
}

func Uninstall(ctx context.Context, request Request) (resultErr error) {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	if err := Validate(request, 0); err != nil {
		return err
	}
	unlock, err := lockWindowsLocalDaemonMigration(ctx)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("Windows installation cleanup failed", resultErr, unlock()) }()
	instance, err := WindowsInstanceForSID(request.OwnerSID)
	if err != nil {
		return err
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return err
	}
	if err := RetireSessionOwners(ctx, request, true); err != nil {
		return err
	}
	runtimeErr := uninstallWindows(ctx, layout, false, request.OwnerSID)
	if runtimeErr != nil {
		return runtimeErr
	}
	lockPath, lockErr := windowsLocalDaemonLockPath(request.StateRoot)
	legacyErr := lockErr
	if lockErr == nil {
		legacyErr = localdaemon.RemoveWindowsLegacyService(ctx, lockPath, request.OwnerSID)
	}
	if legacyErr != nil {
		return legacyErr
	}
	sshConfig, err := windowsOpenSSHConfig(layout, request.OwnerSID)
	if err != nil {
		return err
	}
	return removePaperboatSSHState(ctx, sshConfig)
}

func UninstallPersisted(ctx context.Context, ownerSID string) (resultErr error) {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	unlock, err := lockWindowsLocalDaemonMigration(ctx)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("Windows installation cleanup failed", resultErr, unlock()) }()
	instance, err := WindowsInstanceForSID(ownerSID)
	if err != nil {
		return err
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return err
	}
	preflight, err := newWindowsLifecycleManager(Request{Platform: "windows"}, layout, true)
	if err != nil {
		return err
	}
	if err := preflight.Recover(ctx); err != nil {
		return err
	}
	config, err := LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		return err
	}
	if err := RetireSessionOwners(ctx, windowsRepairRequest(config), true); err != nil {
		return err
	}
	runtimeErr := uninstallWindows(ctx, layout, false, config.OwnerSID)
	if runtimeErr != nil {
		return runtimeErr
	}
	lockPath, lockErr := windowsLocalDaemonLockPath(config.StateRoot)
	legacyErr := lockErr
	if lockErr == nil {
		legacyErr = localdaemon.RemoveWindowsLegacyService(ctx, lockPath, config.OwnerSID)
	}
	if legacyErr != nil {
		return legacyErr
	}
	sshConfig, err := windowsOpenSSHConfig(layout, config.OwnerSID)
	if err != nil {
		return err
	}
	return removePaperboatSSHState(ctx, sshConfig)
}

// Stop stops the persisted hostd and updater services without removing their
// declarations or binaries. It uses pending installers so a missing runtime
// image cannot prevent lifecycle recovery or a durable stop.
func Stop(ctx context.Context, ownerSID string) (resultErr error) {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	unlock, err := lockWindowsLocalDaemonMigration(ctx)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("Windows installation cleanup failed", resultErr, unlock()) }()
	instance, err := WindowsInstanceForSID(ownerSID)
	if err != nil {
		return err
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return err
	}
	lifecycle, err := newWindowsLifecycleManager(Request{Platform: "windows"}, layout, true)
	if err != nil {
		return err
	}
	if err := lifecycle.Recover(ctx); err != nil {
		return err
	}
	return lifecycle.Stop(ctx)
}

// Repair restores the persisted Windows runtime and its role-scoped OpenSSH
// service set. Client repair keeps Paperboat SSH absent.
func Repair(ctx context.Context, ownerSID string) error { return repairWindows(ctx, ownerSID, nil) }

// RepairWindowsIdentity accepts only the privileged coordinator's verified
// effective source when a completed signed transaction superseded native config.
func RepairWindowsIdentity(ctx context.Context, ownerSID string, identity *WindowsRollbackIdentity) error {
	return repairWindows(ctx, ownerSID, identity)
}
func repairWindows(ctx context.Context, ownerSID string, identity *WindowsRollbackIdentity) (resultErr error) {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	// Cold repair uses the same captured replacement boundary as installation.
	// It consumes only the protected installed identity and verified pin.
	coldInstance, err := WindowsInstanceForSID(ownerSID)
	if err != nil {
		return err
	}
	present, err := windowsCarrierPresentForSSH(ctx, coldInstance)
	if err != nil {
		return err
	}
	if !present {
		installed, err := LoadWindowsRuntimeConfigForInstance(coldInstance)
		if err != nil {
			return err
		}
		if identity != nil && !sameCommittedArtifact(installed.Source, identity.Source) {
			return ErrInvalidRequest
		}
		request, err := windowsCarrierInstallRequest(ctx, installed)
		if err != nil {
			return err
		}
		return Install(ctx, request)
	}
	unlock, err := lockWindowsLocalDaemonMigration(ctx)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("Windows installation cleanup failed", resultErr, unlock()) }()
	instance, err := WindowsInstanceForSID(ownerSID)
	if err != nil {
		return err
	}
	layout, err := WindowsLayoutForInstance(instance)
	if err != nil {
		return err
	}
	// Build the pending lifecycle boundary before reading or migrating the
	// persisted config. Missing binaries are valid at this recovery boundary;
	// machine SSH is restored below before this manager is allowed to recover
	// a journal that may restart Hostd.
	preflight, err := newWindowsLifecycleManager(Request{Platform: "windows"}, layout, true)
	if err != nil {
		return err
	}
	config, err := LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		if installNotExistOnly(err) {
			exists, probeErr := windowsRuntimeServiceExists(instance)
			if probeErr != nil {
				return hostInstallFailure("Windows runtime service inspection failed", err, probeErr)
			}
			if !exists {
				return ErrNotInstalled
			}
		}
		return err
	}
	if err := requireWindowsNativeRecoveryOwner(ctx, layout); err != nil {
		return err
	}
	if err := preflightWindowsCarrierCutover(ctx, instance, ownerSID, config.StateRoot); err != nil {
		return err
	}
	if err := preflight.Recover(ctx); err != nil {
		return err
	}
	config, err = LoadWindowsRuntimeConfigForInstance(instance)
	if err != nil {
		return err
	}
	if identity != nil && !sameCommittedArtifact(config.Source, identity.Source) {
		if identity.Source.Validate() != nil || identity.Source.Platform != "windows" || identity.Source.Architecture != config.Source.Architecture {
			return ErrInvalidRequest
		}
		if err := verifyWindowsSource(ctx, layout.Binary, identity.Source, config.OwnerSID); err != nil {
			return err
		}
		config.Source = identity.Source
		config.Artifact = RetargetInstallation(config.Artifact, identity.Source)
	}
	config, err = reconcileWindowsRepairVersion(ctx, config, layout)
	if err != nil {
		return err
	}
	// The persisted helper endpoint is required both for the authenticated
	// Hostd readiness probe and for deterministic recovery. Older repair code
	// passed only the user state and owner SID, allowing SCM rollback to restore
	// Hostd without an application probe or an SSH readiness boundary.
	request := windowsRepairRequest(config)
	if config.SessionOwnerGeneration != "" {
		if _, err := SessionOwnerRecorded(ctx, request); err != nil {
			return err
		}
	} else {
		hostd, _, _, err := windowsRoleInstallers(layout, true)
		if err != nil {
			return err
		}
		status, err := (service.WindowsController{}).Inspect(ctx, hostd.DefinitionPath())
		if err != nil {
			return err
		}
		if status.Running {
			abort, err := PrepareSuppliedMaintenance(ctx, config.HostdSocket, config.TokenFile, false, config.OwnerSID)
			if err != nil {
				return err
			}
			defer abort()
		}
		if err := preflight.Stop(ctx); err != nil {
			return err
		}
	}

	var resumeDaemon func() error
	defer func() {
		if resumeDaemon != nil {
			resultErr = withCleanup("Windows repair cleanup failed", resultErr, resumeDaemon())
		}
	}()

	// Keep one machine SSH service alive across the complete repair. The
	// previous flow prepared PaperboatSshd for preflight recovery, deleted it
	// immediately afterwards, then installed it again inside the role plan.
	// Windows SCM deletion is asynchronous, so that gap could leave the second
	// install marked-for-delete or let Hostd race an absent loopback target.
	return executeWindowsServiceRepairPlan(
		func() error {
			if err := installWindowsSSHAfterActivation(ctx, request, layout); err != nil {
				return hostInstallFailure("prepare Paperboat OpenSSH before lifecycle recovery", err)
			}
			return nil
		},
		func() error {
			return preflight.Recover(ctx)
		},
		func() error {
			resumeDaemon, err = prepareWindowsLoadedLocalDaemonRepair(ctx, request, layout)
			if err != nil {
				return err
			}
			if err := repairWindowsRuntimeBinary(ctx, config, layout); err != nil {
				return err
			}
			instanceRoot, err := WindowsInstanceRoot(instance)
			if err != nil {
				return err
			}
			if err := ensureWindowsMachineDirectory(instanceRoot, config.OwnerSID); err != nil {
				return err
			}
			if err := winenv.EnsureMachinePath(filepath.Dir(layout.Binary)); err != nil {
				return err
			}
			if err := ensureWindowsDirectory(config.StateRoot, config.OwnerSID); err != nil {
				return err
			}
			if err := repairWindowsTreeACL(config.StateRoot, config.OwnerSID); err != nil {
				return err
			}
			if err := ensureWindowsTokenAt(filepath.Join(instanceRoot, "hostd.token"), config.OwnerSID); err != nil {
				return err
			}
			if err := writeWindowsConfigAt(config, instanceRoot); err != nil {
				return err
			}
			return prepareWindowsLocalDaemonMigrationAndState(ctx, request.OwnerSID, request.StateRoot)
		},
		func() error {
			request.Executable = layout.Binary
			request.WorkspaceRoot = config.Workspace
			if err := PrepareSessionOwner(ctx, request); err != nil {
				return err
			}
			if err := repairWindowsRoleServices(ctx, request, layout); err != nil {
				return err
			}
			generation, err := sourceGeneration(config.Source)
			if err != nil {
				return err
			}
			config.SessionOwnerGeneration = generation
			instanceRoot, err := WindowsInstanceRoot(instance)
			if err != nil {
				return err
			}
			return writeWindowsConfigAt(config, instanceRoot)
		},
		func() error {
			return cleanupWindowsSSHAfterRuntimeFailure(ctx, request, layout)
		},
	)
}

// windowsRepairRequest carries the persisted values needed to reconstruct the
// native role boundary. In particular, HelperListenAddress enables the same
// authenticated Hostd readiness probe used during installation; repair must
// not silently fall back to SCM running state alone. Home is the state root's parent, as for the
// carrier: Validate refuses an empty Home, which made every restore of a failed update invalid.
func windowsRepairRequest(config WindowsRuntimeConfig) Request {
	return Request{
		OwnerSID:               config.OwnerSID,
		SessionOwnerGeneration: config.SessionOwnerGeneration,
		StateRoot:              config.StateRoot,
		Home:                   filepath.Dir(config.StateRoot),
		HelperListenAddress:    config.ListenAddress,
		Source:                 config.Source,
	}
}

// windowsRuntimeServiceArguments reports whether a registered service command line is exactly the one the plan declares
// (windowsRuntimeServiceDefinitions): hostd's carries its generation after the instance, the other roles do not.
func windowsRuntimeServiceArguments(arguments []string, role, instance, generation string) bool {
	expected := []string{"daemon", role, "--instance", instance}
	if role == "__runtime-hostd" {
		expected = append(expected, "--generation", generation)
	}
	return len(arguments) == 1+len(expected) && slices.Equal(arguments[1:], expected)
}

func reconcileWindowsRepairVersion(ctx context.Context, config WindowsRuntimeConfig, layout service.Layout) (returnedConfig WindowsRuntimeConfig, resultErr error) {
	manager, err := mgr.Connect()
	if err != nil {
		return config, err
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, manager.Disconnect())
	}()
	hostdName, err := service.WindowsHostdName(config.Instance, sourceGenerationOrAbsent(config.Source))
	if err != nil {
		return config, err
	}
	for _, item := range []struct{ name, argument string }{{hostdName, "__runtime-hostd"}, {"PaperboatUpdated-" + config.Instance, "__runtime-updated"}, {"PaperboatLocalDaemon-" + config.Instance, "__runtime-local-daemon"}} {
		registered, err := manager.OpenService(item.name)
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return config, nil
		}
		if err != nil {
			return config, err
		}
		definition, configErr := registered.Config()
		closeErr := registered.Close()
		if configErr != nil || closeErr != nil {
			return config, errors.Join(configErr, closeErr)
		}
		arguments, err := windows.DecomposeCommandLine(definition.BinaryPathName)
		if err != nil || !windowsRuntimeServiceArguments(arguments, item.argument, config.Instance, sourceGenerationOrAbsent(config.Source)) {
			return config, ErrInvalidRequest
		}
		pinned, pathErr := WindowsPinnedSourcePath(layout, config.Source)
		if pathErr != nil {
			return config, pathErr
		}
		executable := filepath.Clean(arguments[0])
		if !strings.EqualFold(executable, filepath.Clean(layout.Binary)) && !strings.EqualFold(executable, pinned) {
			return config, ErrInvalidRequest
		}
		if !strings.EqualFold(strings.TrimSpace(definition.ServiceStartName), "LocalSystem") {
			return config, ErrInvalidRequest
		}
		if err := verifyWindowsSource(ctx, executable, config.Source, config.OwnerSID); err != nil {
			return config, err
		}
	}
	return config, nil
}

// Purge removes only Paperboat-owned service declarations, slots, tokens, and
// ProgramData state. It is intentionally idempotent so it can finish after a
// reboot or an interrupted uninstall.
func Purge(ctx context.Context, ownerSID string) (resultErr error) {
	return purgeWindows(ctx, ownerSID, false)
}

// PurgeForReset retains the protected canonical CLI slot. No caller-supplied
// path can become a privileged filesystem exclusion.
func PurgeForReset(ctx context.Context, ownerSID string) error {
	err := purgeWindows(ctx, ownerSID, true)
	if err == ErrRemovalAtRestart {
		// The installation that follows a reset lives with retired files, as after an update.
		return nil
	}
	return err
}

func purgeWindows(ctx context.Context, ownerSID string, preserveCLI bool) (resultErr error) {
	if allowed, err := checkAdministrator(); err != nil {
		return err
	} else if !allowed {
		return ErrNotPrivileged
	}
	instance, instanceErr := WindowsInstanceForSID(ownerSID)
	if instanceErr != nil {
		return instanceErr
	}
	layout, layoutErr := WindowsLayoutForInstance(instance)
	if layoutErr != nil {
		return layoutErr
	}
	// Nothing is removed while an update activation still runs: it would rebuild what uninstall removes.
	if err := takeOverWindowsActivation(ctx, layout); err != nil {
		return hostInstallFailure("stopping the running update failed; wait for the update to finish and run the command again", err)
	}
	unlock, err := lockWindowsLocalDaemonMigration(ctx)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("Windows installation cleanup failed", resultErr, unlock()) }()
	var result error
	cleanup := func(name string, operation func() error) {
		if err := operation(); err != nil {
			// The step's name is what tells a failed uninstall apart (FailureDetail).
			result = errors.Join(result, hostInstallFailure(name, err))
		}
	}
	// Purge is a recovery boundary. Keep attempting every independently owned
	// cleanup even when one stale service, task, or firewall record is already
	// unavailable. Returning on the first error strands later-owned roots and
	// makes a retry look like a fresh failure instead of converging.
	persisted, persistedErr := LoadWindowsRuntimeConfigForInstance(instance)
	if installNotExistOnly(persistedErr) {
		persistedErr = nil
	}
	if persistedErr != nil {
		result = errors.Join(result, hostInstallFailure("read Windows runtime metadata", persistedErr))
	}
	keep := ""
	if preserveCLI {
		if persistedErr != nil {
			return result
		}
		if _, err := os.Lstat(layout.Binary); err == nil {
			if persisted.OwnerSID != "" {
				if err := verifyWindowsSource(ctx, layout.Binary, persisted.Source, ownerSID); err != nil {
					return hostInstallFailure("verify retained reset CLI", err)
				}
			} else {
				// Repeated reset has no runtime metadata. Require the fixed
				// slot's protected administrator-owned executable custody.
				trustedOwner, err := windowsRuntimeTrustedOwner()
				if err != nil {
					return err
				}
				dacl := "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;" + ownerSID + ")"
				if err := validateWindowsRuntimeSecurity(layout.Binary, trustedOwner, dacl, "retained reset CLI"); err != nil {
					return err
				}
				if err := secureWindowsFile(layout.Binary, ""); err != nil {
					return err
				}
			}
			keep = layout.Binary
		} else if !installNotExistOnly(err) {
			return err
		}
	}
	// Remove retired logon tasks even when an interrupted uninstall already
	// removed ProgramData and its owner SID record. The task names are strictly
	// limited to Paperboat's hashed legacy daemon namespace.
	cleanup("remove retired Windows daemon task", func() error { return localdaemon.RemoveWindowsLegacyTask(ctx, ownerSID) })
	programDataPresent := true
	instanceRoot, _ := WindowsInstanceRoot(instance)
	if _, err := os.Stat(instanceRoot); installNotExistOnly(err) {
		programDataPresent = false
	} else if err != nil {
		result = errors.Join(result, hostInstallFailure("inspect Windows ProgramData root", err))
	}
	// A replacement killed before it committed leaves its candidate record, session owner and SSH generation
	// declared; their removal below would refuse the mismatch and strand the credentials and logs (F1-09).
	cleanup("remove the interrupted installation's candidate", func() error { return withdrawRecordedWindowsCandidate(ctx, ownerSID) })
	// Windows OpenSSH is a shared WinGet dependency. Purge only removes the
	// dedicated PaperboatSshd service, Paperboat SSH keys/configuration, and
	// firewall deltas that Paperboat recorded as its own. This must happen
	// before the Paperboat runtime slots are removed because their fixed path
	// is the ownership proof for PaperboatSshd.
	if programDataPresent {
		cleanup("remove Paperboat OpenSSH state", func() error {
			sshConfig, err := windowsOpenSSHConfig(layout, ownerSID)
			if err != nil {
				return err
			}
			return removePaperboatSSHState(ctx, sshConfig)
		})
	}
	// Remove SCM declarations before force-terminating any orphaned image. The
	// runtime services have an automatic crash-restart policy; killing their
	// processes first lets SCM bring them back while the release roots are being
	// deleted, which was the observed uninstall non-convergence.
	cleanup("remove Windows runtime services and slots", func() error { return uninstallWindowsKeepingCLI(ctx, layout, true, ownerSID, keep) })
	// A service can have been removed already while its old pb.exe process is
	// still alive. Terminate only the fixed Paperboat executable after SCM no
	// longer owns a restartable declaration, otherwise pb.rollback.exe remains
	// locked and a fresh dashboard install fails halfway through cleanup.
	cleanup("terminate stale Paperboat processes", func() error {
		return terminateStaleWindowsRuntimeProcesses(ctx, layout.Binary, staleWindowsRuntimeProcessPattern)
	})
	if persisted.OwnerSID != "" {
		if lockPath, lockErr := windowsLocalDaemonLockPath(persisted.StateRoot); lockErr != nil {
			result = errors.Join(result, hostInstallFailure("resolve legacy Windows daemon lock", lockErr))
		} else {
			cleanup("remove legacy Windows daemon service", func() error {
				return localdaemon.RemoveWindowsLegacyService(ctx, lockPath, persisted.OwnerSID)
			})
		}
	}
	// The account sweep is shared by uninstall and reset, because both reach
	// Purge. It removes what the ordered steps above missed and names leftovers.
	atRestart, sweepErr := purgeAccountSweepKeepingCLI(ctx, layout, ownerSID, keep)
	result = errors.Join(result, sweepErr)
	if !preserveCLI && result == nil {
		sharedLayout, err := service.DefaultLayout("windows")
		if err != nil {
			return err
		}
		result = hostInstallFailure("remove shared Paperboat directories and logs", purgeWindowsSharedResidue(ctx, sharedLayout, WindowsProgramDataRoot(), instance, ownerSID))
		if result == nil && atRestart {
			result = deleteWindowsSharedParentsAtRestart(sharedLayout, WindowsProgramDataRoot())
		}
	}
	if result == nil && atRestart {
		// Returned bare, so a caller can tell it from a failure by identity.
		return ErrRemovalAtRestart
	}
	return result
}

func terminatePaperboatProcesses(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	// The fresh installer is itself a pb.exe process. Never terminate that
	// process while it is performing the replacement purge, or the dashboard
	// command exits before the new enrollment can complete.
	script := fmt.Sprintf(`$self=%d; Get-CimInstance Win32_Process -Filter "Name = 'pb.exe'" | Where-Object { $_.ProcessId -ne $self } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction Stop }`, os.Getpid())
	command := exec.CommandContext(ctx, processlaunch.SystemTool("powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", script)
	processlaunch.ConfigureBackground(command)
	if err := command.Run(); err != nil {
		return hostInstallFailure("terminating Paperboat runtime processes failed", err, ctx.Err(), context.Cause(ctx))
	}
	return nil
}

func terminateStaleWindowsRuntimeProcesses(ctx context.Context, binary, pattern string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !safeAbsolute(binary) || strings.Contains(binary, "'") {
		return ErrInvalidRequest
	}
	// Match only durable runtime entry points. The dashboard installer itself
	// is a pb.exe bootstrap process and must remain alive while the elevated
	// commit rotates the installed slot.
	script := `$ErrorActionPreference = 'Stop'; $image='` + binary + `'; Get-CimInstance Win32_Process -Filter "Name = 'pb.exe'" | Where-Object { $_.ExecutablePath -ieq $image -and $_.CommandLine -match '` + pattern + `' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction Stop }`
	command := exec.CommandContext(ctx, processlaunch.SystemTool("powershell.exe"), "-NoProfile", "-NonInteractive", "-Command", script)
	processlaunch.ConfigureBackground(command)
	if err := command.Run(); err != nil {
		return hostInstallFailure("terminating Paperboat runtime processes failed", err, ctx.Err(), context.Cause(ctx))
	}
	return nil
}

const staleWindowsRuntimeProcessPattern = `__(runtime-(hostd|worker|updated|local-daemon|config)|local-daemon|windows-sshd-service)`

// staleWindowsHandoverProcessPattern is the sweep of an activation that hands the serving hostd generation over: its
// hostd and worker stay.
const staleWindowsHandoverProcessPattern = `__(runtime-(updated|local-daemon|config)|local-daemon|windows-sshd-service)`

const staleWindowsRuntimeProcessScript = `$ErrorActionPreference = 'Stop'; Get-CimInstance Win32_Process -Filter "Name = 'pb.exe'" | Where-Object { $_.CommandLine -match '` + staleWindowsRuntimeProcessPattern + `' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction Stop }`

func uninstallWindows(ctx context.Context, layout service.Layout, purge bool, ownerSID string) error {
	return uninstallWindowsKeepingCLI(ctx, layout, purge, ownerSID, "")
}

func uninstallWindowsKeepingCLI(ctx context.Context, layout service.Layout, purge bool, ownerSID, keep string) error {
	// A purge is a recovery boundary: a step that fails is reported under its name and the later steps still run,
	// so a half-upgraded installation loses everything that can be removed in one run. Uninstall stops at once.
	var result error
	if err := windowsfirewall.Remove(ctx, service.ExecRunner{}, windowsfirewall.Group(layout.Instance)); err != nil {
		if !purge {
			return hostInstallFailure("remove the Windows Firewall rules", err)
		}
		result = hostInstallFailure("remove the Windows Firewall rules", err)
	}
	if err := removeWindowsRuntimeGenerations(ctx, layout, ownerSID, purge); err != nil {
		if !purge {
			return err
		}
		result = hostInstallFailure("remove session owner, carrier and SSH generations", err)
	}
	// Optional configuration sync is owned by the same enrolled instance.
	// Stop/remove it before removing its protected executable and metadata.
	configDefinition, err := windowsConfigServiceDefinitionForLayout(layout)
	if err != nil {
		return errors.Join(result, err)
	}
	configInstaller, err := service.NewPending(configDefinition)
	if err != nil {
		return errors.Join(result, err)
	}
	if err := configInstaller.Uninstall(ctx); err != nil {
		if !purge {
			return err
		}
		result = errors.Join(result, hostInstallFailure("remove configuration sync service", err))
	}
	if purge {
		// Explicit removal does not restore an interrupted installation. Protected
		// declarations plus exact SCM ownership suffice even after slots vanished.
		result = errors.Join(result, purgeServiceDeclarations(ctx, `C:\ProgramData\Paperboat\services`, layout.Instance, (service.WindowsController{}).Remove))
	} else {
		hostd, updater, daemon, err := windowsRoleInstallers(layout, true)
		if err != nil {
			return err
		}
		lifecycle, err := newWindowsLifecycleManagerForInstallers(layout, hostd, daemon, updater, nil)
		if err != nil {
			return err
		}
		// Recovery remains fail closed for service declarations and binaries, but
		// independently-owned registration residue must still converge. A corrupt
		// lifecycle journal must not strand the fixed machine PATH entry forever.
		recovered := true
		if err := lifecycle.Recover(ctx); err != nil {
			result = errors.Join(result, err)
			recovered = false
		}
		if recovered {
			result = errors.Join(result, lifecycle.Uninstall(ctx))
		}
		if result != nil {
			return result
		}
	}
	if keep == "" {
		result = errors.Join(result, winenv.RemoveMachinePath(filepath.Dir(layout.Binary)))
	}
	configPath, _ := WindowsInstanceConfigPath(layout.Instance)
	tokenPath, _ := WindowsInstanceTokenPath(layout.Instance)
	for _, path := range []string{configPath, tokenPath} {
		if err := os.Remove(path); err != nil && !installNotExistOnly(err) {
			result = errors.Join(result, err)
		}
	}
	// Purge removes the account's directories in its account sweep, after every process that runs an image from
	// them has been ended: removing them here failed with "Access is denied" while an old CLI was still running.
	return result
}

func serviceNameForKind(kind string) string {
	switch kind {
	case service.UpdaterKind:
		return "PaperboatUpdated"
	case service.DaemonKind:
		return "PaperboatLocalDaemon"
	default:
		return "PaperboatHostd"
	}
}
func removeWindowsActivatorService(ctx context.Context, layout service.Layout) error {
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	name := "PaperboatUpdateActivator-" + layout.Instance
	current, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return manager.Disconnect()
	}
	if err != nil {
		return hostInstallFailure("Windows activator inspection failed", err, manager.Disconnect())
	}
	config, configErr := current.Config()
	closeErr := current.Close()
	disconnectErr := manager.Disconnect()
	if configErr != nil || closeErr != nil || disconnectErr != nil {
		return errors.Join(configErr, closeErr, disconnectErr)
	}
	arguments, err := windows.DecomposeCommandLine(config.BinaryPathName)
	if err != nil || len(arguments) != 5 || arguments[3] != "--instance" || arguments[4] != layout.Instance || !windowsActivatorServiceOwned(layout, filepath.Clean(arguments[0]), arguments[1:], config.ServiceStartName) {
		return errors.Join(service.ErrInvalidDefinition, err)
	}
	return takeOverWindowsActivator(ctx, name)
}

// windowsActivatorExitWait bounds the wait for a stopped activator: it cancels the activation, rolls back (bounded
// by the release's rollback timeout, at most 5 min) and restores the updater before its process exits.
// It must fit the purge's elevation budget (elevation.PurgeDuration, 10 min) with room for the rest of the purge.
var windowsActivatorExitWait = 7 * time.Minute

// takeOverWindowsActivation retires a running update activation before uninstall removes what it manages, like
// Linux LockUnixActivationForUninstall. It runs before the installation lock, which the activator holds through its
// health check. The stopped activator restarts the updater, and an updater that still finds the journal starts a
// new activator, so the journal is retired once the activator exited and a recreated activator is taken over too.
func takeOverWindowsActivation(ctx context.Context, layout service.Layout) error {
	if ctx == nil {
		return ErrInvalidRequest
	}
	// One deadline for the whole takeover, so it fits the purge budget however often it repeats.
	ctx, cancel := context.WithTimeout(ctx, windowsActivatorExitWait)
	defer cancel()
	// The journal path is updated's windowsActivationJournalPath (StateRoot is layout.UpdateStateRoot).
	journal := filepath.Join(layout.UpdateStateRoot, "activation", "journal.json")
	// An updater that read the journal before it was retired can recreate the activator, and the activator's
	// rollback can rewrite the journal and re-enable the updater: repeat until none of them came back.
	for {
		if err := disableWindowsUpdater(ctx, layout); err != nil {
			return err
		}
		if err := removeWindowsActivatorService(ctx, layout); err != nil {
			return err
		}
		if err := disableWindowsUpdater(ctx, layout); err != nil {
			return err
		}
		if err := os.Remove(journal); err != nil && !installNotExistOnly(err) {
			return err
		}
		if settled, err := windowsActivationRetired(layout, journal); err != nil || settled {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// windowsActivationRetired reports whether no activator is declared, the updater is disabled and stopped (or
// gone) and the journal is absent.
func windowsActivationRetired(layout service.Layout, journal string) (bool, error) {
	if _, err := os.Lstat(journal); err == nil || !installNotExistOnly(err) {
		return false, nil
	}
	manager, err := mgr.Connect()
	if err != nil {
		return false, err
	}
	defer manager.Disconnect()
	if activator, err := manager.OpenService("PaperboatUpdateActivator-" + layout.Instance); err == nil {
		activator.Close()
		return false, nil
	} else if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return false, err
	}
	updater, err := manager.OpenService("PaperboatUpdated-" + layout.Instance)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer updater.Close()
	config, err := updater.Config()
	if err != nil {
		return false, err
	}
	status, err := updater.Query()
	if err != nil {
		return false, err
	}
	return config.StartType == mgr.StartDisabled && status.State == svc.Stopped, nil
}

// disableWindowsUpdater keeps SCM from starting the updater, then stops it. Purge deletes it afterwards.
func disableWindowsUpdater(ctx context.Context, layout service.Layout) error {
	name := "PaperboatUpdated-" + layout.Instance
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	current, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return manager.Disconnect()
	}
	if err != nil {
		return errors.Join(err, manager.Disconnect())
	}
	config, err := current.Config()
	if err == nil && config.StartType != mgr.StartDisabled {
		config.StartType = mgr.StartDisabled
		if err = current.UpdateConfig(config); errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			err = nil // purge already deleted it: SCM starts it no more
		}
	}
	if err := errors.Join(err, current.Close(), manager.Disconnect()); err != nil {
		return err
	}
	return stopWindowsServiceNames(ctx, []string{name})
}

// takeOverWindowsActivator deletes the activator's declaration first, so SCM can neither restart it (recovery
// actions) nor start it again, then stops it and waits for its process to exit. Removing services while it still
// ran left both versions installed (1250b6ee82).
func takeOverWindowsActivator(ctx context.Context, name string) (resultErr error) {
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, manager.Disconnect())
	}()
	current, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, current.Close())
	}()
	if err := current.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return err
	}
	process := windows.Handle(0)
	defer func() {
		if process != 0 {
			resultErr = withCleanup("Windows installation cleanup failed", resultErr, windows.CloseHandle(process))
		}
	}()
	for {
		status, err := current.Query()
		if err != nil {
			return err
		}
		if process == 0 && status.State != svc.Stopped && status.ProcessId != 0 {
			opened, err := windows.OpenProcess(windows.SYNCHRONIZE, false, status.ProcessId)
			// Invalid: it already exited. Denied: no handle, so the loop polls SCM instead.
			if err != nil && !errors.Is(err, windows.ERROR_INVALID_PARAMETER) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				return err
			}
			// The handle is the activator's only if SCM still reports that process afterwards (PID reuse).
			if again, err := current.Query(); err != nil || again.State == svc.Stopped || again.ProcessId != status.ProcessId {
				if opened != 0 {
					_ = windows.CloseHandle(opened)
				}
				if err != nil {
					return err
				}
				continue
			}
			process = opened
		}
		if status.State == svc.Stopped && process == 0 {
			return nil
		}
		if status.State == svc.Running || status.State == svc.StartPending || status.State == svc.Paused {
			// A start-pending service refuses the stop: it is sent again on the next turn.
			if _, err := current.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) && !errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) && !errors.Is(err, windows.ERROR_SERVICE_REQUEST_TIMEOUT) {
				return err
			}
		}
		if process != 0 {
			state, err := windows.WaitForSingleObject(process, 100)
			if err != nil {
				return err
			}
			if state == windows.WAIT_OBJECT_0 {
				return nil
			}
		} else {
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
		if err := ctx.Err(); err != nil { // the takeover's deadline (windowsActivatorExitWait)
			return err
		}
	}
}

// installWindowsRoleServices starts the runtime roles of an activation whose carrier is present and whose OpenSSH
// generation installWindows has already prepared.
func installWindowsRoleServices(ctx context.Context, request Request, layout service.Layout, upgradeMode string) error {
	return executeWindowsServiceInstallPlan(
		func() error { return nil },
		func() error {
			if err := prepareWindowsLocalDaemonMigrationAndState(ctx, request.OwnerSID, request.StateRoot); err != nil {
				return hostInstallFailure("migrate Paperboat local daemon task", err)
			}
			return nil
		},
		func() error {
			// The daemon's readiness is proved by the plan's afterStart hook.
			cleanupServices, err := installWindowsServicesWithRollback(ctx, request, layout, upgradeMode)
			if err != nil {
				return err
			}
			if err := localdaemon.RemoveWindowsLegacyTask(ctx, request.OwnerSID); err != nil {
				return errors.Join(err, rollbackWindowsServicePlan(cleanupServices))
			}
			return nil
		},
		func() error { return cleanupWindowsSSHAfterRuntimeFailure(ctx, request, layout) },
	)
}

type windowsServicePlanInstaller struct {
	installer  *service.Installer
	controller service.WindowsController
	component  *service.NativeTransactionalComponent
}

func (step windowsServicePlanInstaller) DefinitionPath() string {
	return step.installer.DefinitionPath()
}

func (step windowsServicePlanInstaller) Install(ctx context.Context) error {
	if step.component == nil {
		return service.ErrInvalidDefinition
	}
	return step.component.Install(ctx)
}

func (step windowsServicePlanInstaller) Start(ctx context.Context) error {
	if step.component != nil {
		return step.component.Start(ctx)
	}
	return step.controller.Start(ctx, step.installer.DefinitionPath())
}

func (step windowsServicePlanInstaller) Uninstall(ctx context.Context) error {
	if step.component == nil {
		return service.ErrInvalidDefinition
	}
	return step.component.Uninstall(ctx)
}

func installWindowsServicesWithRollback(ctx context.Context, request Request, layout service.Layout, upgradeMode string) (func() error, error) {
	configRoot, err := WindowsInstanceRoot(layout.Instance)
	if err != nil {
		return nil, err
	}
	pinned, err := ensureWindowsPinnedRuntime(ctx, layout, request.Source, request.OwnerSID)
	if err != nil {
		return nil, err
	}
	return executeWindowsServiceStepsWithHook(ctx, windowsRuntimeServiceDefinitions(layout, sourceGenerationOrAbsent(request.Source), pinned), func(item windowsRuntimeServiceDefinition) (windowsServicePlanStep, error) {
		installer, err := service.New(service.Config{
			Platform: "windows", Kind: item.kind, Instance: layout.Instance, Generation: item.generation, ConfigRoot: configRoot,
			Executable: item.executable, User: "Paperboat", Group: "Paperboat",
			Arguments: item.arguments, Controller: service.WindowsController{}, UpgradeMode: upgradeMode,
		})
		if err != nil {
			return nil, err
		}
		controller := service.WindowsController{}
		component, err := service.NewNativeTransactionalComponent(service.NativeTransactionalComponentConfig{Installer: installer, Controller: controller})
		if err != nil {
			return nil, err
		}
		return windowsServicePlanInstaller{installer: installer, controller: controller, component: component}, nil
	}, windowsServiceRegistrationPresent, true, func(_ int, definition windowsRuntimeServiceDefinition) error {
		if definition.kind != service.DaemonKind {
			return nil
		}
		return waitWindowsLocalDaemonReady(ctx, request.OwnerSID, request.StateRoot)
	})
}

// windowsServiceRegistrationPresent records the native SCM state before the
// installer publishes a declaration. Definition files are durable recovery
// metadata, not proof that a service is registered: a stale file must not make
// rollback leave a service created by the current attempt behind. Inspect
// also rejects a same-name foreign registration or orphaned SCM service.
func windowsServiceRegistrationPresent(ctx context.Context, path string) (bool, error) {
	status, err := (service.WindowsController{}).Inspect(ctx, path)
	if err != nil {
		return false, err
	}
	return status.Registered, nil
}

func repairWindowsServices(ctx context.Context, layout service.Layout, kinds ...string) error {
	_, err := repairWindowsServicesWithRollback(ctx, layout, kinds...)
	return err
}

func repairWindowsServicesWithRollback(ctx context.Context, layout service.Layout, kinds ...string) (func() error, error) {
	configRoot, err := WindowsInstanceRoot(layout.Instance)
	if err != nil {
		return nil, err
	}
	wanted := make(map[string]struct{}, len(kinds))
	for _, kind := range kinds {
		wanted[kind] = struct{}{}
	}
	definitions := make([]windowsRuntimeServiceDefinition, 0, len(wanted))
	pinned, err := installedWindowsPinnedRuntime(layout)
	if err != nil {
		return nil, err
	}
	for _, item := range windowsRuntimeServiceDefinitions(layout, installedWindowsHostdGeneration(layout.Instance), pinned) {
		image, imageErr := windowsRoleRuntime(layout, item.kind)
		if imageErr != nil {
			return nil, imageErr
		}
		item.executable = image
		if len(wanted) == 0 {
			definitions = append(definitions, item)
			continue
		}
		if _, ok := wanted[item.kind]; ok {
			definitions = append(definitions, item)
		}
	}
	return executeWindowsServiceSteps(ctx, definitions, func(item windowsRuntimeServiceDefinition) (windowsServicePlanStep, error) {
		installer, err := service.New(service.Config{
			Platform: "windows", Kind: item.kind, Instance: layout.Instance, Generation: item.generation, ConfigRoot: configRoot,
			Executable: item.executable, User: "Paperboat", Group: "Paperboat",
			Arguments: item.arguments, Controller: service.WindowsController{}, UpgradeMode: service.UpgradeReload,
		})
		if err != nil {
			return nil, err
		}
		controller := service.WindowsController{}
		component, err := service.NewNativeTransactionalComponent(service.NativeTransactionalComponentConfig{Installer: installer, Controller: controller})
		if err != nil {
			return nil, err
		}
		return windowsServicePlanInstaller{installer: installer, controller: controller, component: component}, nil
	}, windowsServiceRegistrationPresent, true)
}

func rollbackWindowsServicePlan(cleanup func() error) error {
	if cleanup == nil {
		return nil
	}
	return cleanup()
}

// repairWindowsRoleServices repairs the native role declarations after the
// persisted config and runtime binary have been restored. PaperboatSshd is
// intentionally not installed here: machine repair establishes it before
// lifecycle recovery and keeps it in place until this final phase succeeds.
func repairWindowsRoleServices(ctx context.Context, request Request, layout service.Layout) error {
	// Preserve the canonical Hostd -> LocalDaemon -> Updated role order.
	// Updated's SCM Running handshake is published only after its protected
	// control listener is ready; the existing native Start waits for that state.
	cleanupServices, err := repairWindowsServicesWithRollback(ctx, layout, service.HostdKind, service.DaemonKind, service.UpdaterKind)
	if err != nil {
		return err
	}
	if err := waitWindowsLocalDaemonVersion(ctx, request); err != nil {
		return errors.Join(err, rollbackWindowsServicePlan(cleanupServices))
	}
	if err := localdaemon.RemoveWindowsLegacyTask(ctx, request.OwnerSID); err != nil {
		return errors.Join(err, rollbackWindowsServicePlan(cleanupServices))
	}
	return nil
}

func windowsRoleInstallers(layout service.Layout, allowMissingExecutable bool) (*service.Installer, *service.Installer, *service.Installer, error) {
	runtimeCurrent, err := installedWindowsPinnedRuntime(layout)
	if err != nil {
		if !allowMissingExecutable || !installNotExistOnly(err) {
			return nil, nil, nil, err
		}
		runtimeCurrent = layout.Binary
	}
	configRoot, err := WindowsInstanceRoot(layout.Instance)
	if err != nil {
		return nil, nil, nil, err
	}
	newInstaller := func(kind string, arguments []string, generation ...string) (*service.Installer, error) {
		image, imageErr := windowsRoleRuntime(layout, kind)
		if imageErr != nil {
			if !allowMissingExecutable || !installNotExistOnly(imageErr) {
				return nil, imageErr
			}
			image = runtimeCurrent
		}
		config := service.Config{Platform: "windows", Kind: kind, Instance: layout.Instance, ConfigRoot: configRoot, Executable: image, User: "Paperboat", Group: "Paperboat", Arguments: arguments, Controller: service.WindowsController{}}
		if len(generation) == 1 {
			config.Generation = generation[0]
		}
		if allowMissingExecutable {
			return service.NewPending(config)
		}
		return service.New(config)
	}
	instanceArgs := []string{"--instance", layout.Instance}
	generation := installedWindowsHostdGeneration(layout.Instance)
	hostd, err := newInstaller(service.HostdKind, append([]string{"daemon", "__runtime-hostd"}, append(instanceArgs, "--generation", generation)...), generation)
	if err != nil {
		return nil, nil, nil, err
	}
	updater, err := newInstaller(service.UpdaterKind, append([]string{"daemon", "__runtime-updated"}, instanceArgs...))
	if err != nil {
		return nil, nil, nil, err
	}
	daemon, err := newInstaller(service.DaemonKind, append([]string{"daemon", "__runtime-local-daemon"}, instanceArgs...))
	if err != nil {
		return nil, nil, nil, err
	}
	return hostd, updater, daemon, nil
}

func newWindowsLifecycleManager(request Request, layout service.Layout, allowMissingExecutable bool) (*service.LifecycleManager, error) {
	hostd, updater, daemon, err := windowsRoleInstallers(layout, allowMissingExecutable)
	if err != nil {
		return nil, err
	}
	return newWindowsLifecycleManagerForInstallers(layout, hostd, daemon, updater, &request)
}

func newWindowsLifecycleManagerForInstallers(layout service.Layout, hostd, daemon, updater *service.Installer, request *Request) (*service.LifecycleManager, error) {
	return windowsLifecycleManagerWithState(layout, hostd, daemon, updater, request, windowsInstallationState{layout: layout})
}
func newWindowsLifecycleWithState(request Request, layout service.Layout, state service.NativeInstallationState) (*service.LifecycleManager, error) {
	hostd, updater, daemon, err := windowsRoleInstallers(layout, true)
	if err != nil {
		return nil, err
	}
	return windowsLifecycleManagerWithState(layout, hostd, daemon, updater, &request, state)
}
func windowsLifecycleManagerWithState(layout service.Layout, hostd, daemon, updater *service.Installer, request *Request, state service.NativeInstallationState) (*service.LifecycleManager, error) {
	var probe func(context.Context) error
	if request != nil && request.HelperListenAddress != "" && !windowsHostdParked(request.StateRoot) {
		var err error
		probe, err = service.NewHTTPReadinessProbe("http://" + request.HelperListenAddress + "/healthz")
		if err != nil {
			return nil, err
		}
	}
	hostdComponent, err := hostd.NativeComponent(probe)
	if err != nil {
		return nil, err
	}
	var daemonProbe func(context.Context) error
	if request != nil && request.OwnerSID != "" && request.StateRoot != "" {
		daemonProbe = func(ctx context.Context) error {
			return waitWindowsLocalDaemonReady(ctx, request.OwnerSID, request.StateRoot)
		}
	}
	daemonComponent, err := daemon.NativeComponent(daemonProbe)
	if err != nil {
		return nil, err
	}
	updaterComponent, err := updater.NativeComponent(nil)
	if err != nil {
		return nil, err
	}
	carrierInstaller, carrierProbe, carrierGeneration, err := windowsCarrierLifecycleInstaller(context.Background(), layout, request)
	if err != nil {
		return nil, err
	}
	carrierComponent, err := carrierInstaller.NativeComponent(carrierProbe)
	if err != nil {
		return nil, err
	}
	components := []service.TransactionalComponent{windowsCarrierComponent{carrierComponent, carrierConfigPath(layout.Instance), carrierGeneration}}
	instanceRoot, err := WindowsInstanceRoot(layout.Instance)
	if err != nil {
		return nil, err
	}
	components = append(components, hostdComponent, daemonComponent, updaterComponent)
	coldRoles, err := windowsColdRoleInstallers(layout)
	if err != nil {
		return nil, err
	}
	for _, role := range coldRoles[3:] {
		component, err := role.NativeComponent(nil)
		if err != nil {
			return nil, err
		}
		components = append(components, component)
	}
	return service.NewLifecycleManager(service.LifecycleConfig{
		StateRoot:          filepath.Join(instanceRoot, "service-lifecycle"),
		Components:         components,
		NativeInstallation: state,
	})
}

// ValidateFresh is Validate for a new installation (bootstrap), which must also name a valid Paperboat
// server. Validate alone does not check the control URL: an existing installation whose stored URL is
// empty or not normalized must still commit, repair, update and uninstall.
func ValidateFresh(request Request) error {
	if err := ValidateControlURL(request.ControlURL); err != nil {
		return hostInstallFailure("invalid Paperboat server URL", ErrInvalidRequest, err)
	}
	return Validate(request, 0)
}

func Validate(request Request, _ int) error {
	if request.Schema != SchemaV1 {
		return hostInstallFailure("schema", ErrInvalidRequest)
	}
	if request.Platform != runtime.GOOS {
		return hostInstallFailure("platform", ErrInvalidRequest)
	}
	if request.User == "" {
		return hostInstallFailure("user", ErrInvalidRequest)
	}
	if request.OwnerSID == "" || !validSID(request.OwnerSID) {
		return hostInstallFailure("owner SID", ErrInvalidRequest)
	}
	if request.UserMachineID == "" {
		return hostInstallFailure("machine ID", ErrInvalidRequest)
	}
	if request.EnrollmentPending {
		return hostInstallFailure("enrollment is pending", ErrInvalidRequest)
	}
	listenHost, listenPort, listenErr := net.SplitHostPort(request.HelperListenAddress)
	if listenErr != nil || listenPort == "" || net.ParseIP(listenHost) == nil || !net.ParseIP(listenHost).IsLoopback() {
		return hostInstallFailure("helper listen address", ErrInvalidRequest)
	}
	if err := bootstrap.VerifyArtifactTarget(request.Artifact); request.Source.Distribution == installsource.Official && (err != nil || request.Artifact.Platform != "windows") {
		return hostInstallFailure("artifact descriptor", ErrInvalidRequest, err)
	}
	if err := request.Source.Validate(); err != nil || request.Source.Platform != "windows" || request.Source.Architecture != runtime.GOARCH {
		return hostInstallFailure("source", ErrInvalidRequest, err)
	}
	for _, item := range []struct{ name, path string }{{"executable", request.Executable}, {"home", request.Home}, {"state root", request.StateRoot}, {"workspace root", request.WorkspaceRoot}} {
		if !safeAbsolute(item.path) {
			return hostInstallFailure("Paperboat installation operation failed", ErrInvalidRequest)
		}
	}
	if err := request.Source.Verify(request.Executable); err != nil {
		return hostInstallFailure("executable format", ErrInvalidRequest, err)
	}
	return nil
}

func writeWindowsConfig(config WindowsRuntimeConfig) error {
	return writeWindowsConfigAt(config, WindowsProgramDataRoot())
}

func writeWindowsConfigAt(config WindowsRuntimeConfig, root string) error {
	if !validWindowsConfig(config) {
		return ErrInvalidRequest
	}
	body, err := json.Marshal(config)
	if err != nil {
		return err
	}
	if err := ensureWindowsMachineDirectory(root, config.OwnerSID); err != nil {
		return err
	}
	fileDACL := windowsRuntimeCurrentFileDACL(config.OwnerSID)
	if err := windowssecurity.WithRestorePrivilege(func() error {
		return atomicfile.Write(filepath.Join(root, "runtime-install.json"), body, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: "O:SY" + fileDACL})
	}); err != nil {
		return err
	}
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return err
	}
	return applyWindowsOwnedDACL(filepath.Join(root, "runtime-install.json"), trustedOwner, fileDACL)
}

func validWindowsConfig(config WindowsRuntimeConfig) bool {
	host, port, listenErr := net.SplitHostPort(config.ListenAddress)
	tokenValid := config.TokenFile == WindowsHostdTokenPath() && config.Instance == ""
	if config.Instance != "" {
		want, err := WindowsInstanceForSID(config.OwnerSID)
		token, tokenErr := WindowsInstanceTokenPath(config.Instance)
		tokenValid = err == nil && tokenErr == nil && want == config.Instance && config.TokenFile == token
	}
	bound := config.MachineID != "" && !config.EnrollmentPending && (config.Source.Distribution == installsource.Custom || bootstrap.VerifyArtifactTarget(config.Artifact) == nil && config.Artifact.Platform == "windows" && config.Artifact.Architecture == runtime.GOARCH)
	unbound := config.MachineID == "" && config.EnrollmentPending
	rollbackValid := (config.RollbackSource == nil && !config.RollbackSigned) || config.RollbackSource != nil && config.RollbackSource.Validate() == nil && config.RollbackSource.Platform == "windows" && config.RollbackSource.Architecture == runtime.GOARCH && (!config.RollbackSigned || config.RollbackSource.Distribution == installsource.Official)
	// A legacy machine-wide configuration (no instance) has no hostd generation pipes.
	socketValid := config.Instance == "" && config.HostdSocket == "" && config.HandoverFrom == ""
	if generation, err := sourceGeneration(config.Source); err == nil && config.Instance != "" {
		socket, socketErr := windowsHostdSocket(config.Instance, generation)
		from, ours := strings.CutPrefix(config.HandoverFrom, strings.TrimSuffix(socket, generation))
		socketValid = socketErr == nil && config.HostdSocket == socket && (config.HandoverFrom == "" || ours && from != generation && sessionowner.ValidGeneration(from))
	}
	return config.Schema == windowsConfigSchema && socketValid && validSID(config.OwnerSID) && tokenValid && config.User != "" && safeAbsolute(config.StateRoot) && safeAbsolute(config.Workspace) && (bound || unbound) && config.Source.Validate() == nil && config.Source.Platform == "windows" && config.Source.Architecture == runtime.GOARCH && rollbackValid && listenErr == nil && port != "" && net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()
}
func safeAbsolute(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsAny(path, "\x00\r\n")
}
func validSID(value string) bool {
	sid, err := windows.StringToSid(value)
	return err == nil && sid != nil && sid.IsValid()
}

func ensureWindowsToken(ownerSID string) error {
	return ensureWindowsTokenAt(WindowsHostdTokenPath(), ownerSID)
}

func ensureWindowsTokenAt(path, ownerSID string) error {
	if err := secureWindowsFile(path, ""); err == nil {
		info, statErr := os.Stat(path)
		if statErr != nil {
			return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, statErr)
		}
		if info.Size() != 32 {
			return ErrInvalidRequest
		}
		trustedOwner, ownerErr := windowsRuntimeTrustedOwner()
		if ownerErr != nil {
			return ownerErr
		}
		if err := validateWindowsRuntimeSecurity(path, trustedOwner, windowsRuntimeCurrentFileDACL(ownerSID), "token"); err != nil {
			return err
		}
		return nil
	} else if !installNotExistOnly(err) {
		return err
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return err
	}
	if err := windowssecurity.WithRestorePrivilege(func() error {
		return atomicfile.Write(path, token, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: "O:SY" + windowsRuntimeCurrentFileDACL(ownerSID)})
	}); err != nil {
		return err
	}
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return err
	}
	return applyWindowsOwnedDACL(path, trustedOwner, windowsRuntimeCurrentFileDACL(ownerSID))
}

func ensureWindowsMachineDirectory(path, ownerSID string) error {
	return ensureWindowsProtectedMachineDirectory(path, ownerSID, windowsRuntimeCurrentRootDACL(ownerSID))
}

func ensureWindowsProtectedMachineDirectory(path, ownerSID, access string) (resultErr error) {
	if !safeAbsolute(path) || !validSID(ownerSID) {
		return ErrInvalidRequest
	}
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return err
	}
	_, statErr := os.Lstat(path)
	if installNotExistOnly(statErr) {
		if err := createWindowsRuntimeRoot(path, trustedOwner, access); err == nil {
			// Creation and the BA-to-SYSTEM owner transition were verified through
			// one nonshared, non-reparse handle. Do not weaken that proof by
			// resolving the path again after the trusted handle is closed.
			return nil
		} else if err != windows.ERROR_ALREADY_EXISTS {
			return err
		}
	} else if statErr != nil {
		return statErr
	}
	info, err := os.Lstat(path)
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidRequest
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrInvalidRequest
	}
	// A lifecycle transaction pins this root as an ancestor. Already-correct
	// custody needs no exclusive writer and must not conflict with that pin.
	probe, err := openWindowsRuntimeSecurityObject(path)
	if err != nil {
		return err
	}
	probeErr := checkWindowsRuntimeHandleSecurity(probe, trustedOwner, access)
	closeErr := windows.CloseHandle(probe)
	if closeErr != nil {
		return closeErr
	}
	if probeErr == nil {
		return nil
	}
	handle, _, err := openWindowsRuntimeObject(path, true)
	if err != nil {
		return err
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, windows.CloseHandle(handle))
	}()
	// A pre-existing machine root may be created by MSI under SYSTEM. A process
	// cut between protected creation and the owner transfer may leave the exact
	// Administrators-owned current-DACL transition. WiX also creates DATAROOT
	// with an Administrators owner and a protected SYSTEM/Administrators-only
	// DACL before the enrolled SID is known. Both states exclude the enrolled
	// user's filtered token and are safe to complete through this held handle.
	// Reject every other owner or DACL without rewriting it.
	matched, probeErr := windowssecurity.CheckHandleOwnerMatchesSID(handle, trustedOwner)
	if probeErr != nil {
		return probeErr
	}
	if !matched {
		administrators, ownerErr := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
		if ownerErr != nil {
			return ownerErr
		}
		matched, ownerErr = windowssecurity.CheckHandleOwnerMatchesSID(handle, administrators)
		if ownerErr != nil {
			return ownerErr
		}
		if !matched {
			return ErrInvalidRequest
		}
		trustedTransition := false
		for _, dacl := range []string{access, windowsRuntimeCurrentRootDACL(ownerSID), windowsRuntimeMSIBootstrapRootDACL(), windowsRuntimeStandaloneBootstrapRootDACL()} {
			matched, probeErr = windowssecurity.CheckProtectedHandleDACLMatches(handle, dacl)
			if probeErr != nil {
				return probeErr
			}
			if matched {
				trustedTransition = true
				break
			}
		}
		if !trustedTransition {
			return ErrInvalidRequest
		}
	}

	return applyWindowsHandleOwnedDACL(handle, trustedOwner, access)
}

func windowsRuntimeTrustedOwner() (*windows.SID, error) {
	return windows.CreateWellKnownSid(windows.WinLocalSystemSid)
}

func windowsRuntimeLegacyFileDACL(ownerSID string) string {
	return "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + ownerSID + ")"
}

func windowsRuntimeLegacyRootDACL(ownerSID string) string {
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + ownerSID + ")"
}

func windowsRuntimeCurrentFileDACL(ownerSID string) string {
	return "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;" + ownerSID + ")"
}

func windowsRuntimeCurrentRootDACL(ownerSID string) string {
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;" + ownerSID + ")"
}

func windowsRuntimeMSIBootstrapRootDACL() string {
	return "D:P(A;;FA;;;SY)(A;;FA;;;BA)"
}

// The standalone dashboard installer creates ProgramData through the normal
// inherited Windows directory ACL before a machine owner SID exists. Accept
// only that exact protected inherited bootstrap state, then atomically replace
// it with the final SYSTEM-owned, enrolled-user-readable runtime ACL. Any
// additional or changed ACE remains fail-closed.
func windowsRuntimeStandaloneBootstrapRootDACL() string {
	return "D:AI(A;OICIID;FA;;;SY)(A;OICIID;FA;;;BA)(A;OICIIOID;GA;;;CO)(A;OICIID;0x1200a9;;;BU)(A;CIID;DCLCRPCR;;;BU)"
}

func windowsRuntimeSecurityMatches(path string, owner *windows.SID, dacl string) bool {
	handle, err := openWindowsRuntimeSecurityObject(path)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	return windowsRuntimeHandleSecurityMatches(handle, owner, dacl)
}

func validateWindowsRuntimeSecurity(path string, owner *windows.SID, dacl, stage string) (resultErr error) {
	handle, err := openWindowsRuntimeSecurityObject(path)
	if err != nil {
		return hostInstallFailure("opening Windows runtime security failed at "+stage, err)
	}
	defer func() {
		resultErr = withCleanup("validating Windows runtime security failed", resultErr, windows.CloseHandle(handle))
	}()
	// The stage names the object whose owner or DACL is wrong (pin cleanup refused silently on a Windows test VM).
	return hostInstallFailure("Windows runtime owner or DACL check failed at "+stage, checkWindowsRuntimeHandleSecurity(handle, owner, dacl))
}
func checkWindowsRuntimeHandleSecurity(handle windows.Handle, owner *windows.SID, dacl string) error {
	matched, err := windowssecurity.CheckHandleOwnerMatchesSID(handle, owner)
	if err != nil {
		return hostInstallFailure("checking Windows runtime owner failed", err)
	}
	if !matched {
		return ErrInvalidRequest
	}
	matched, err = windowssecurity.CheckProtectedHandleDACLMatches(handle, dacl)
	if err != nil {
		return hostInstallFailure("checking Windows runtime DACL failed", err)
	}
	if !matched {
		return ErrInvalidRequest
	}
	return nil
}
func checkWindowsRuntimeMigrationHandleSecurity(handle windows.Handle, legacyOwner, trustedOwner *windows.SID, legacyDACL, currentDACL string) error {
	err := checkWindowsRuntimeHandleSecurity(handle, legacyOwner, legacyDACL)
	if err == nil {
		return nil
	}
	if err != ErrInvalidRequest {
		return err
	}
	return checkWindowsRuntimeHandleSecurity(handle, trustedOwner, currentDACL)
}

func openWindowsRuntimeSecurityObject(path string) (windows.Handle, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
		if err == nil {
			err = ErrInvalidRequest
		}
		return 0, err
	}
	pathUTF16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	flags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if info.IsDir() {
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	handle, err := windows.CreateFile(pathUTF16, windows.GENERIC_READ|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return 0, err
	}
	var information windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &information); err != nil {
		return 0, hostInstallFailure("opening Windows runtime object failed", err, windows.CloseHandle(handle))
	}
	isDirectory := information.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if information.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || isDirectory != info.IsDir() {
		return 0, hostInstallFailure("invalid Windows runtime object", ErrInvalidRequest, windows.CloseHandle(handle))
	}
	return handle, nil
}

func windowsRuntimeMigrationSecurityMatches(path string, legacyOwner, trustedOwner *windows.SID, legacyDACL, currentDACL string) bool {
	return windowsRuntimeSecurityMatches(path, legacyOwner, legacyDACL) || windowsRuntimeSecurityMatches(path, trustedOwner, currentDACL)
}

func windowsRuntimeHandleSecurityMatches(handle windows.Handle, owner *windows.SID, dacl string) bool {
	return windowssecurity.HandleOwnerMatchesSID(handle, owner) && windowssecurity.ProtectedHandleDACLMatches(handle, dacl)
}

func windowsRuntimeMigrationHandleSecurityMatches(handle windows.Handle, legacyOwner, trustedOwner *windows.SID, legacyDACL, currentDACL string) bool {
	return windowsRuntimeHandleSecurityMatches(handle, legacyOwner, legacyDACL) || windowsRuntimeHandleSecurityMatches(handle, trustedOwner, currentDACL)
}

func openWindowsRuntimeObject(path string, directory bool) (windows.Handle, windows.ByHandleFileInformation, error) {
	pathUTF16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, windows.ByHandleFileInformation{}, err
	}
	flags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if directory {
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	handle, err := windows.CreateFile(pathUTF16, windows.GENERIC_READ|windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER, 0, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return 0, windows.ByHandleFileInformation{}, err
	}
	var information windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &information); err != nil {
		return 0, windows.ByHandleFileInformation{}, hostInstallFailure("opening Windows runtime object failed", err, windows.CloseHandle(handle))
	}
	isDirectory := information.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if information.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || isDirectory != directory {
		return 0, windows.ByHandleFileInformation{}, hostInstallFailure("invalid Windows runtime object", ErrInvalidRequest, windows.CloseHandle(handle))
	}
	return handle, information, nil
}

func applyWindowsHandleOwnedDACL(handle windows.Handle, owner *windows.SID, access string) error {
	if owner == nil || !owner.IsValid() {
		return ErrInvalidRequest
	}
	descriptor, err := windows.SecurityDescriptorFromString(access)
	if err != nil {
		return err
	}
	absoluteDescriptor, err := descriptor.ToAbsolute()
	if err != nil {
		return err
	}
	dacl, _, err := absoluteDescriptor.DACL()
	if err != nil {
		return err
	}
	if err := windowssecurity.WithRestorePrivilege(func() error {
		if setErr := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); setErr != nil {
			return setErr
		}
		runtime.KeepAlive(absoluteDescriptor)
		if matched, err := windowssecurity.CheckProtectedHandleDACLMatches(handle, access); err != nil || !matched {
			return hostInstallFailure("validate rewritten object protected DACL", ErrInvalidRequest, err)
		}
		return windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
	}); err != nil {
		return err
	}
	runtime.KeepAlive(absoluteDescriptor)
	if err := checkWindowsRuntimeHandleSecurity(handle, owner, access); err != nil {
		return err
	}
	return nil
}

func applyWindowsOwnedDACL(path string, owner *windows.SID, access string) error {
	if owner == nil || !owner.IsValid() {
		return ErrInvalidRequest
	}
	descriptor, err := windows.SecurityDescriptorFromString(access)
	if err != nil {
		return err
	}
	absoluteDescriptor, err := descriptor.ToAbsolute()
	if err != nil {
		return err
	}
	dacl, _, err := absoluteDescriptor.DACL()
	if err != nil {
		return err
	}
	if err := windowssecurity.WithRestorePrivilege(func() error {
		if setErr := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); setErr != nil {
			return setErr
		}
		runtime.KeepAlive(absoluteDescriptor)
		if matched, err := windowssecurity.CheckProtectedDACLMatches(path, access); err != nil || !matched {
			return hostInstallFailure("validate rewritten object protected DACL", ErrInvalidRequest, err)
		}
		return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
	}); err != nil {
		return err
	}
	runtime.KeepAlive(absoluteDescriptor)
	if err := validateWindowsRuntimeSecurity(path, owner, access, "rewritten object"); err != nil {
		return err
	}
	return nil
}

func createWindowsRuntimeRoot(path string, owner *windows.SID, dacl string) error {
	// Administrators is a trusted creation owner in an elevated token. The
	// final protected DACL gives the enrolled user read/execute only, so the
	// object is safe while its owner is transferred to SYSTEM.
	descriptor, err := windows.SecurityDescriptorFromString(dacl)
	if err != nil {
		return err
	}
	attributes := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: descriptor,
	}
	pathUTF16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	created := false
	err = windowssecurity.WithRestorePrivilegeAndOwner(administrators, func() (resultErr error) {
		if err := windows.CreateDirectory(pathUTF16, &attributes); err != nil {
			return err
		}
		created = true
		handle, openErr := windows.CreateFile(pathUTF16, windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if openErr != nil {
			return openErr
		}
		defer func() {
			resultErr = withCleanup("Windows runtime root cleanup failed", resultErr, windows.CloseHandle(handle))
		}()
		var information windows.ByHandleFileInformation
		if infoErr := windows.GetFileInformationByHandle(handle, &information); infoErr != nil {
			return infoErr
		}
		if information.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || information.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return ErrInvalidRequest
		}
		if err := checkWindowsRuntimeHandleSecurity(handle, administrators, dacl); err != nil {
			return hostInstallFailure("invalid Windows runtime root security", windows.ERROR_INVALID_SECURITY_DESCR, err)
		}
		finalDescriptor, descriptorErr := windows.SecurityDescriptorFromString(dacl)
		if descriptorErr != nil {
			return descriptorErr
		}
		absoluteDescriptor, descriptorErr := finalDescriptor.ToAbsolute()
		if descriptorErr != nil {
			return descriptorErr
		}
		finalDACL, _, descriptorErr := absoluteDescriptor.DACL()
		if descriptorErr != nil {
			return descriptorErr
		}
		descriptorErr = windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, finalDACL, nil)
		runtime.KeepAlive(absoluteDescriptor)
		if descriptorErr != nil {
			return descriptorErr
		}
		if matched, err := windowssecurity.CheckProtectedHandleDACLMatches(handle, dacl); err != nil || !matched {
			return hostInstallFailure("validate created Windows runtime root protected DACL", ErrInvalidRequest, err)
		}
		if descriptorErr = windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil); descriptorErr != nil {
			return descriptorErr
		}
		if err := checkWindowsRuntimeHandleSecurity(handle, owner, dacl); err != nil {
			return hostInstallFailure("invalid Windows runtime root security", windows.ERROR_INVALID_SECURITY_DESCR, err)
		}
		return nil
	})
	runtime.KeepAlive(descriptor)
	if err != nil {
		removeErr := error(nil)
		if created {
			removeErr = os.Remove(path)
			if installNotExistOnly(removeErr) {
				removeErr = nil
			}
		}
		if removeErr != nil {
			return errors.Join(err, removeErr)
		}
		return err
	}
	return nil
}

// windowsRuntimePaths returns the only active executable and its two protected
// transaction slots.
func windowsRuntimePaths(layout service.Layout) (current, rollback, staged string) {
	return layout.Binary, layout.BinaryRollback, layout.BinaryStaged
}

func stageWindowsBinary(ctx context.Context, source, current, rollback string, installSource installsource.Source, ownerSID string, expectedTarget *releaseindex.Target) (resultErr error) {
	publish, discard, err := prepareStagedWindowsBinary(ctx, source, current, rollback, installSource, ownerSID, expectedTarget)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("staged Windows runtime cleanup failed", resultErr, discard()) }()
	return publish(ctx)
}

// prepareStagedWindowsBinary writes and verifies source next to current, without touching the slot, so an activation
// can do it while the runtime still serves (t4 on a Windows test VM: 1.36 s inside the outage). publish then rotates the
// slot: current to rollback, the staged file to current. discard removes a staged file that was not published.
func prepareStagedWindowsBinary(ctx context.Context, source, current, rollback string, installSource installsource.Source, ownerSID string, expectedTarget *releaseindex.Target) (publish func(context.Context) error, discard func() error, resultErr error) {
	none := func() error { return nil }
	if err := ensureWindowsExecutableDirectory(filepath.Dir(current), ownerSID); err != nil {
		return nil, nil, hostInstallFailure("prepare runtime slot", err)
	}
	if err := ensureWindowsExecutableDirectory(filepath.Dir(rollback), ownerSID); err != nil {
		return nil, nil, hostInstallFailure("prepare runtime rollback slot", err)
	}
	if err := secureWindowsFile(source, ""); err != nil {
		return nil, nil, hostInstallFailure("validate downloaded runtime file", err)
	}
	if err := installSource.Verify(source); err != nil {
		return nil, nil, suppliedRuntimeSourceFailure{cause: err}
	}
	if installSource.Distribution == installsource.Official {
		sourceVerifyCtx, cancelSourceVerify := context.WithTimeout(ctx, 30*time.Second)
		defer cancelSourceVerify()
		if err := nativesignature.New(nil).Verify(sourceVerifyCtx, source, "windows", installSource.Architecture); err != nil {
			return nil, nil, hostInstallFailure("downloaded runtime Authenticode", ErrInvalidRequest, err)
		}
	}
	// The dashboard bootstrap may execute the verified binary directly from the
	// installed active slot. That process necessarily keeps the image open on
	// Windows, so rotating the slot would fail with a sharing violation. The
	// image has already passed every integrity and signature check above; leave
	// it in place and let service installation bind to the same executable.
	if filepath.Clean(source) == filepath.Clean(current) {
		return func(context.Context) error { return nil }, none, nil
	}
	body, err := readInstallFile(source, 256<<20)
	if err != nil {
		return nil, nil, hostInstallFailure("read staged runtime", ErrInvalidRequest, err)
	}
	if len(body) < 1 || len(body) > 256<<20 {
		return nil, nil, hostInstallFailure("read staged runtime", ErrInvalidRequest)
	}
	if expectedTarget != nil {
		digest := sha256.Sum256(body)
		if int64(len(body)) != expectedTarget.Length || hex.EncodeToString(digest[:]) != expectedTarget.SHA256 {
			return nil, nil, hostInstallFailure("staged runtime bytes do not match signed metadata", ErrInvalidRequest)
		}
	}
	return stageWindowsRuntimeFile(ctx, body, current, rollback, installSource, ownerSID)
}

// stageWindowsRuntimeFile writes body beside current and verifies it. Every failure removes the staged file. publish
// verifies the staged file again right before it rotates the slot, because it waited across the cutover: bytes
// swapped since staging are refused before anything is renamed (review of 5356e280a).
func stageWindowsRuntimeFile(ctx context.Context, body []byte, current, rollback string, installSource installsource.Source, ownerSID string) (publish func(context.Context) error, discard func() error, resultErr error) {
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, nil, err
	}
	//paperboat:allow-source-policy atomic-replacement owner=windows-host-install reason=same-directory-verified-runtime-staging
	temporaryPath := filepath.Join(filepath.Dir(current), ".paperboat-runtime-"+hex.EncodeToString(suffix[:])+".exe")
	remove := func() error { return removeInstallFile(temporaryPath) }
	defer func() {
		if resultErr != nil {
			resultErr = withCleanup("staged Windows runtime cleanup failed", resultErr, remove())
		}
	}()
	publicDACL := "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;BU)"
	if ownerSID != "" {
		publicDACL = "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;" + ownerSID + ")"
	}
	if err := writeStagedWindowsRuntime(temporaryPath, body, "O:SY"+publicDACL); err != nil {
		if diskspace.IsFull(err) {
			return nil, nil, hostInstallFailure("staging installation failed: no free disk space", ErrInsufficientSpace, err)
		}
		return nil, nil, err
	}
	verify := func(ctx context.Context) error {
		return verifyStagedWindowsRuntime(ctx, temporaryPath, installSource, publicDACL)
	}
	if err := verify(ctx); err != nil {
		return nil, nil, err
	}
	return func(ctx context.Context) error {
		if err := verify(ctx); err != nil {
			return err
		}
		return rotateWindowsRuntimeSlot(ctx, temporaryPath, current, rollback)
	}, remove, nil
}

// rotateWindowsRuntimeSlot makes staged the current runtime and the current one the rollback. The previous rollback
// image is only moved aside until current has taken its place, and is put back when a later rename fails: a double
// failure must not lose the image a rollback needs (review of 5356e280a). It is deleted only after both renames.
func rotateWindowsRuntimeSlot(ctx context.Context, staged, current, rollback string) error {
	// Without a current image there is nothing to rotate, and the rollback image is the only good one: keep it.
	if _, err := os.Stat(current); installNotExistOnly(err) {
		//paperboat:allow-source-policy atomic-replacement owner=windows-host-install reason=verified-staged-runtime-activation
		return renameWindowsRuntimeSlot(staged, current)
	} else if err != nil {
		return hostInstallFailure("inspect current runtime", err)
	}
	aside := rollback + ".aside"
	if err := removeWindowsFileWithRetry(ctx, aside); err != nil {
		return err
	}
	movedAside := false
	if _, err := os.Stat(rollback); err == nil {
		//paperboat:allow-source-policy atomic-replacement owner=windows-host-install reason=previous-rollback-kept-aside-until-rotation
		if err := renameWindowsRuntimeSlot(rollback, aside); err != nil {
			return err
		}
		movedAside = true
	} else if !installNotExistOnly(err) {
		return err
	}
	restoreAside := func() error {
		if !movedAside {
			return nil
		}
		//paperboat:allow-source-policy atomic-replacement owner=windows-host-install reason=restore-previous-rollback
		return renameWindowsRuntimeSlot(aside, rollback)
	}
	//paperboat:allow-source-policy atomic-replacement owner=windows-host-install reason=current-to-rollback-slot-transition
	if err := renameWindowsRuntimeSlot(current, rollback); err != nil {
		return hostInstallFailure("runtime rollback slot rotation failed", err, restoreAside())
	}
	//paperboat:allow-source-policy atomic-replacement owner=windows-host-install reason=verified-staged-runtime-activation
	if err := renameWindowsRuntimeSlot(staged, current); err != nil {
		//paperboat:allow-source-policy atomic-replacement owner=windows-host-install reason=restore-rollback-after-activation-failure
		return hostInstallFailure("runtime publication and rollback failed", err, renameWindowsRuntimeSlot(rollback, current), restoreAside())
	}
	if movedAside {
		return removeWindowsFileWithRetry(ctx, aside)
	}
	return nil
}

// renameWindowsRuntimeSlot is the slot rename a test replaces to fail one step.
var renameWindowsRuntimeSlot = os.Rename

// writeStagedWindowsRuntime and the checks are the steps tests replace (TestWindowsStagedRuntime*): writing a
// SYSTEM-owned file needs the restore privilege the test process lacks.
var writeStagedWindowsRuntime = func(path string, body []byte, securityDescriptor string) error {
	return windowssecurity.WithRestorePrivilege(func() error {
		return atomicfile.Write(path, body, atomicfile.Options{Mode: 0o755, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: securityDescriptor})
	})
}

var stagedWindowsRuntimeCheck = func(_ string, check func() error) error { return check() }

// verifyStagedWindowsRuntime proves a staged runtime is the verified source, signed when official, and still the
// SYSTEM-owned file with its exact ACL.
func verifyStagedWindowsRuntime(ctx context.Context, path string, installSource installsource.Source, dacl string) error {
	checks := []struct {
		name  string
		check func() error
	}{
		{"format", func() error {
			if err := binarytarget.Validate(path, "windows", installSource.Architecture); err != nil {
				return hostInstallFailure("staged runtime executable format", ErrInvalidRequest, err)
			}
			return nil
		}},
		{"bytes", func() error {
			if err := installSource.Verify(path); err != nil {
				return hostInstallFailure("staged runtime bytes changed", ErrInvalidRequest, err)
			}
			return nil
		}},
		{"authenticode", func() error {
			if installSource.Distribution != installsource.Official {
				return nil
			}
			verifyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if err := nativesignature.New(nil).Verify(verifyCtx, path, "windows", installSource.Architecture); err != nil {
				return hostInstallFailure("staged runtime Authenticode", ErrInvalidRequest, err)
			}
			return nil
		}},
		{"owner", func() error {
			trustedOwner, err := windowsRuntimeTrustedOwner()
			if err != nil {
				return err
			}
			return validateWindowsRuntimeSecurity(path, trustedOwner, dacl, "staged executable")
		}},
	}
	for _, c := range checks {
		if err := stagedWindowsRuntimeCheck(c.name, c.check); err != nil {
			return err
		}
	}
	return nil
}

// removeWindowsFileWithRetry frees a slot. A file that another process still holds open is retried with a bounded
// backoff (a scanner's handle goes away). A running program's image can never be deleted on Windows, only renamed
// (the user's own `pb update` runs from the previous bin\pb.exe, which is then the rollback slot): it is moved aside
// under a retired name, registered for deletion at restart (MoveFileEx MOVEFILE_DELAY_UNTIL_REBOOT, the documented
// way to remove a file in use), and removed by the next call once the process has exited.
func removeWindowsFileWithRetry(ctx context.Context, path string) error {
	if stale, err := filepath.Glob(path + windowsRetiredSuffix + "*"); err == nil {
		for _, retired := range stale {
			_ = os.Remove(retired) // still running: stays for the next call or the restart
		}
	}
	var last error
	for attempt := 0; attempt < 10; attempt++ {
		err := os.Remove(path)
		if err == nil || installNotExistOnly(err) {
			return nil
		}
		last = err
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) && attempt >= 1 {
			break // a mapped image; waiting does not help
		}
		select {
		case <-ctx.Done():
			return hostInstallFailure("runtime file cleanup canceled", last, ctx.Err(), context.Cause(ctx))
		case <-time.After(500 * time.Millisecond):
		}
	}
	retired := path + windowsRetiredSuffix + strconv.FormatInt(time.Now().UnixNano(), 36)
	//paperboat:allow-source-policy atomic-replacement owner=windows-host-install reason=retire-running-image-that-cannot-be-deleted
	if err := os.Rename(path, retired); err != nil {
		return hostInstallFailure("runtime file is in use and could not be moved aside", last, err)
	}
	if pointer, err := windows.UTF16PtrFromString(retired); err == nil {
		_ = deleteWindowsFileAtRestart(pointer) // last resort; the sweep above normally removes it first
	}
	return nil
}

const windowsRetiredSuffix = ".retired-"

var deleteWindowsFileAtRestart = func(path *uint16) error {
	return windows.MoveFileEx(path, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
}

func ensureWindowsExecutableDirectory(path, readerSID string) error {
	if !safeAbsolute(path) {
		return ErrInvalidRequest
	}
	if err := service.CreateProtectedWindowsDirectory(path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidRequest
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrInvalidRequest
	}
	if err := requireWindowsAdministratorOwner(path); err != nil {
		return err
	}
	if readerSID == "" {
		readerSID = "BU"
	} else if !validSID(readerSID) {
		return ErrInvalidRequest
	}
	dacl := "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;" + readerSID + ")"
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return err
	}
	return applyWindowsOwnedDACL(path, trustedOwner, dacl)
}

// requireWindowsAdministratorOwner refuses a directory another account created: Users may create folders under
// ProgramData, so C:\ProgramData\Paperboat may be planted before install. Only SYSTEM or Administrators can own
// one this install or an earlier one made; such a directory is re-secured, anything else is left untouched.
func requireWindowsAdministratorOwner(path string) (resultErr error) {
	handle, err := openWindowsRuntimeSecurityObject(path)
	if err != nil {
		return hostInstallFailure("opening "+path+" to check its owner failed", err)
	}
	defer func() {
		resultErr = withCleanup("checking the owner of "+path+" failed", resultErr, windows.CloseHandle(handle))
	}()
	for _, kind := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid} {
		sid, err := windows.CreateWellKnownSid(kind)
		if err != nil {
			return err
		}
		matched, err := windowssecurity.CheckHandleOwnerMatchesSID(handle, sid)
		if err != nil {
			return hostInstallFailure("checking the owner of "+path+" failed", err)
		}
		if matched {
			return nil
		}
	}
	return hostInstallFailure("Paperboat refuses "+path+": another account owns it; remove it as an administrator and run pb install again", ErrInvalidRequest)
}

func repairWindowsRuntimeBinary(ctx context.Context, config WindowsRuntimeConfig, layout service.Layout) (resultErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, rollback, _ := windowsRuntimePaths(layout)
	quarantine := current + ".repair-quarantine"
	verifyCandidate := func(path string) error { return verifyWindowsSource(ctx, path, config.Source, config.OwnerSID) }
	verifyRollback := func(path string) error { return verifyWindowsRollbackBinary(ctx, config, layout, path) }
	// Repair custody before verification; this does not authorize the bytes.
	// Hash and native signature are checked again under the protected ACL.
	if err := secureWindowsFile(current, ""); err == nil {
		if err := applyWindowsExecutableACL(current, config.OwnerSID); err != nil {
			return err
		}
	}
	currentErr := verifyCandidate(current)
	if currentErr == nil {
		return hostInstallFailure("Windows recovery cleanup failed", removeInstallFile(quarantine), applyWindowsExecutableACL(current, config.OwnerSID))
	}
	pinned, pinErr := WindowsPinnedSourcePath(layout, config.Source)
	if pinErr != nil {
		return pinErr
	}
	if verifyCandidate(pinned) == nil {
		return stageWindowsBinary(ctx, pinned, current, rollback, config.Source, config.OwnerSID, nil)
	}
	if _, err := os.Stat(current); installNotExistOnly(err) && verifyCandidate(quarantine) == nil {
		//paperboat:allow-source-policy atomic-replacement owner=windows-host-repair reason=verified-quarantine-runtime-restoration
		if err := os.Rename(quarantine, current); err != nil {
			return err
		}
		return applyWindowsExecutableACL(current, config.OwnerSID)
	}
	if err := removeInstallFile(quarantine); err != nil {
		return err
	}
	currentExists := false
	if _, err := os.Stat(current); err == nil {
		currentExists = true
		//paperboat:allow-source-policy atomic-replacement owner=windows-host-repair reason=current-runtime-quarantine-before-verification
		if err := os.Rename(current, quarantine); err != nil {
			return err
		}
	} else if !installNotExistOnly(err) {
		return err
	}
	restoreCurrent := func() error {
		if currentExists {
			//paperboat:allow-source-policy atomic-replacement owner=windows-host-repair reason=restore-quarantined-current-runtime
			return os.Rename(quarantine, current)
		}
		return nil
	}
	rollbackErr := verifyRollback(rollback)
	if rollbackErr == nil {
		if err := ctx.Err(); err != nil {
			return hostInstallFailure("Windows runtime recovery failed", currentErr, rollbackErr, err, restoreCurrent())
		}
		//paperboat:allow-source-policy atomic-replacement owner=windows-host-repair reason=verified-rollback-runtime-activation
		if err := os.Rename(rollback, current); err != nil {
			return hostInstallFailure("Windows runtime recovery failed", currentErr, rollbackErr, err, restoreCurrent())
		}
		return hostInstallFailure("Windows recovery cleanup failed", removeInstallFile(quarantine), applyWindowsExecutableACL(current, config.OwnerSID))
	}
	if config.Source.Distribution == installsource.Custom {
		return hostInstallFailure("custom Paperboat runtime has no verified local recovery slot", ErrInvalidRequest, currentErr, rollbackErr, restoreCurrent())
	}
	repairState := filepath.Join(layout.UpdateStateRoot, "repair-tuf")
	repairTarget := InstallationTarget(config.Source)
	artifactPath, err := bootstrap.FetchVerifiedArtifact(ctx, repairTarget, repairState, nil)
	if err != nil {
		return hostInstallFailure("Windows runtime recovery failed", currentErr, rollbackErr, err, restoreCurrent())
	}
	if err := stageWindowsBinary(ctx, artifactPath, current, rollback, config.Source, config.OwnerSID, nil); err != nil {
		return hostInstallFailure("Windows runtime recovery failed", currentErr, rollbackErr, err, restoreCurrent())
	}
	return removeInstallFile(quarantine)
}

func applyWindowsExecutableACL(path, ownerSID string) error {
	if !validSID(ownerSID) {
		return ErrInvalidRequest
	}
	if err := secureWindowsFile(path, ""); err != nil {
		return err
	}
	owner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return err
	}
	return applyWindowsOwnedDACL(path, owner, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;"+ownerSID+")")
}

func verifyWindowsSource(ctx context.Context, path string, source installsource.Source, ownerSID string) error {
	if err := secureWindowsFile(path, ""); err != nil {
		return err
	}
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return err
	}
	dacl := "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;" + ownerSID + ")"
	if err := validateWindowsRuntimeSecurity(path, trustedOwner, dacl, "retained runtime source"); err != nil {
		return err
	}
	if err := source.Verify(path); err != nil {
		return err
	}
	if source.Distribution == installsource.Official {
		return verifyWindowsInstalledBinary(ctx, path, source.Architecture)
	}
	return nil
}

func verifyWindowsInstalledBinary(ctx context.Context, path, architecture string) error {
	if err := secureWindowsFile(path, ""); err != nil {
		return err
	}
	if err := binarytarget.Validate(path, "windows", architecture); err != nil {
		return err
	}
	verifyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return nativesignature.New(nil).Verify(verifyCtx, path, "windows", architecture)
}

func ensureWindowsDirectory(path, ownerSID string) error {
	if !safeAbsolute(path) {
		return ErrInvalidRequest
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrInvalidRequest
	}
	return applyWindowsACL(path, ownerSID, true)
}

// PrepareWindowsLocalDaemonState repairs the enrolled user's LocalDaemon
// state before an SCM service starts. Windows S4U logon SIDs are temporary;
// state inherited from one service session must therefore be rebound to the
// permanent enrolled SID by the elevated installer or updater.
func PrepareWindowsLocalDaemonState(runtimeStateRoot, ownerSID string) (resultErr error) {
	lockPath, err := windowsLocalDaemonLockPath(runtimeStateRoot)
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if !validSID(ownerSID) {
		return ErrInvalidRequest
	}
	root := filepath.Dir(lockPath)
	if err := rejectWindowsReparseAncestors(root); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if err := rejectWindowsReparseAncestors(root); err != nil {
		return err
	}
	owner, err := windows.StringToSid(ownerSID)
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if owner == nil || !owner.IsValid() {
		return ErrInvalidRequest
	}
	handle, err := openWindowsLocalDaemonStateRoot(root)
	if err != nil {
		return err
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, windows.CloseHandle(handle))
	}()
	rootFinal, err := windowsFinalPath(handle)
	if err != nil || !strings.EqualFold(rootFinal, windowsExpectedFinalPath(root)) {
		return errors.Join(err, ErrInvalidRequest)
	}
	// Existing lock, owner, and diagnostic files can retain a protected DACL
	// from an earlier S4U session. Repair the bounded Paperboat-owned subtree
	// while the root remains pinned against replacement.
	access := windowsLocalDaemonStateRootDACL(ownerSID)
	if err := repairWindowsTreeHandles(root, handle, owner, access); err != nil {
		return err
	}
	return checkWindowsRuntimeHandleSecurity(handle, owner, access)
}

func rejectWindowsReparseAncestors(path string) error {
	path = filepath.Clean(path)
	volume := filepath.VolumeName(path)
	if volume == "" || !filepath.IsAbs(path) {
		return ErrInvalidRequest
	}
	root := volume + string(filepath.Separator)
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return ErrInvalidRequest
	}
	current := root
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if installNotExistOnly(statErr) {
			break
		}
		if statErr != nil {
			return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, statErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrInvalidRequest
		}
		attributes, attrErr := windows.GetFileAttributes(windows.StringToUTF16Ptr(current))
		if attrErr != nil {
			return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, attrErr)
		}
		if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return ErrInvalidRequest
		}
	}
	return nil
}

func openWindowsLocalDaemonStateRoot(path string) (windows.Handle, error) {
	return openWindowsLocalDaemonStateObject(path, true)
}

func openWindowsLocalDaemonStateObject(path string, directory bool) (windows.Handle, error) {
	pointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	flags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if directory {
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	// FILE_READ_DATA (FILE_LIST_DIRECTORY) makes the share mode bind: a handle with only security access skips the
	// share check, so without it the missing FILE_SHARE_DELETE did not stop a delete or rename of the held entry.
	access := uint32(windows.FILE_READ_DATA | windows.READ_CONTROL | windows.WRITE_DAC | windows.WRITE_OWNER)
	handle, err := windows.CreateFile(pointer, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return 0, err
	}
	var information windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &information); err != nil {
		return 0, hostInstallFailure("opening Windows runtime object failed", err, windows.CloseHandle(handle))
	}
	isDirectory := information.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if information.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || isDirectory != directory {
		return 0, hostInstallFailure("invalid Windows runtime object", ErrInvalidRequest, windows.CloseHandle(handle))
	}
	return handle, nil
}

// windowsTreeRepairValidated runs between validation and the change (tests swap entries there).
var windowsTreeRepairValidated = func() {}

// repairWindowsTreeHandles gives the pinned rootHandle, then every entry of the tree under it, the enrolled
// owner and a protected DACL, acting on opened handles only, as Windows-safe tree walkers do (Go's os.RemoveAll and
// golang.org/x/sys handle-relative opens, Rust's remove_dir_all fix for CVE-2022-21658: never re-resolve a checked
// path). Each entry is opened once without following reparse points and with no FILE_SHARE_DELETE, checked (final
// path under the root, one link for files) and held open until the end, so no checked entry or its parent can be
// renamed, deleted or swapped for a link before its handle is changed. DACLs are written with
// SetKernelObjectSecurity, which, unlike SetSecurityInfo/SetNamedSecurityInfo, does not propagate inheritable ACEs
// to existing children (Microsoft: SetFileSecurity "does not propagate"), so an entry created after the checks —
// say a new hard link to a file outside the tree — is never touched.
func repairWindowsTreeHandles(root string, rootHandle windows.Handle, owner *windows.SID, rootAccess string) (resultErr error) {
	if !safeAbsolute(root) || owner == nil || !owner.IsValid() {
		return ErrInvalidRequest
	}
	rootFinal, err := windowsFinalPath(rootHandle)
	if err != nil {
		return err
	}
	rootPrefix := strings.ToLower(strings.TrimRight(rootFinal, `\/`) + string(filepath.Separator))
	type entry struct {
		handle windows.Handle
		dir    bool
	}
	var held []entry
	defer func() {
		for _, item := range held {
			resultErr = withCleanup("Windows installation cleanup failed", resultErr, windows.CloseHandle(item.handle))
		}
	}()
	err = filepath.WalkDir(root, func(path string, dirEntry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		if len(held) >= windowsTreeRepairMaxEntries {
			return hostInstallFailure("Paperboat user state holds too many entries to repair", ErrInvalidRequest)
		}
		handle, err := openWindowsLocalDaemonStateObject(path, dirEntry.IsDir())
		if err != nil {
			return err
		}
		finalPath, finalErr := windowsFinalPath(handle)
		var information windows.ByHandleFileInformation
		infoErr := windows.GetFileInformationByHandle(handle, &information)
		if finalErr != nil || infoErr != nil || !strings.HasPrefix(strings.ToLower(finalPath), rootPrefix) || !dirEntry.IsDir() && information.NumberOfLinks != 1 {
			return errors.Join(finalErr, infoErr, windows.CloseHandle(handle), ErrInvalidRequest)
		}
		if dirEntry.IsDir() && strings.HasSuffix(dirEntry.Name(), config.SharedLockDirectorySuffix) {
			// A shared credential lock is validated against its exact creation DACL (no inheritance flags): giving it the
			// tree's inheritable one made it unreleasable and wedged the carrier until it was removed by hand. It is
			// left alone only when its DACL is protected.
			if err := errors.Join(checkWindowsHandleDACLProtected(handle), windows.CloseHandle(handle)); err != nil {
				return err
			}
			return filepath.SkipDir
		}
		held = append(held, entry{handle, dirEntry.IsDir()})
		return nil
	})
	if err != nil {
		return err
	}
	windowsTreeRepairValidated()
	fileAccess := "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + owner.String() + ")"
	directoryAccess := windowssecurity.OwnerFullControlDirectoryDACL(owner.String())
	// Parent first: each directory is closed to other writers before its children are changed.
	if err := setWindowsHandleOwnedDACLWithoutPropagation(rootHandle, owner, rootAccess); err != nil {
		return err
	}
	for _, item := range held {
		access := directoryAccess
		if !item.dir {
			access = fileAccess
			// A new hard link to a held file can still be made; refuse rather than change a file named outside.
			var information windows.ByHandleFileInformation
			if err := windows.GetFileInformationByHandle(item.handle, &information); err != nil || information.NumberOfLinks != 1 {
				return errors.Join(err, ErrInvalidRequest)
			}
		}
		if err := setWindowsHandleOwnedDACLWithoutPropagation(item.handle, owner, access); err != nil {
			return err
		}
	}
	return nil
}

// shortcut: a fixed cap on held handles; raise it if real user-state trees approach it.
const windowsTreeRepairMaxEntries = 1 << 16

func setWindowsHandleOwnedDACLWithoutPropagation(handle windows.Handle, owner *windows.SID, access string) error {
	descriptor, err := windows.SecurityDescriptorFromString(access)
	if err != nil {
		return err
	}
	if err := windowssecurity.WithRestorePrivilege(func() error {
		if err := windows.SetKernelObjectSecurity(handle, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, descriptor); err != nil {
			return err
		}
		ownerDescriptor, err := windows.NewSecurityDescriptor()
		if err != nil {
			return err
		}
		if err := ownerDescriptor.SetOwner(owner, false); err != nil {
			return err
		}
		return windows.SetKernelObjectSecurity(handle, windows.OWNER_SECURITY_INFORMATION, ownerDescriptor)
	}); err != nil {
		return err
	}
	runtime.KeepAlive(descriptor)
	runtime.KeepAlive(owner)
	return checkWindowsRuntimeHandleSecurity(handle, owner, access)
}

func checkWindowsHandleDACLProtected(handle windows.Handle) error {
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	control, _, err := descriptor.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return errors.Join(err, ErrInvalidRequest)
	}
	return nil
}

func windowsFinalPath(handle windows.Handle) (string, error) {
	buffer := make([]uint16, 512)
	for {
		length, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil {
			return "", err
		}
		if length == 0 {
			return "", ErrInvalidRequest
		}
		if int(length) < len(buffer) {
			return filepath.Clean(windows.UTF16ToString(buffer[:length])), nil
		}
		if length > 32<<10 {
			return "", ErrInvalidRequest
		}
		buffer = make([]uint16, int(length)+1)
	}
}

func windowsExpectedFinalPath(path string) string {
	path = filepath.Clean(windowssecurity.LongPath(path)) // the handle's final path uses long names
	if strings.HasPrefix(path, `\\`) {
		return filepath.Clean(`\\?\UNC\` + strings.TrimPrefix(path, `\\`))
	}
	return filepath.Clean(`\\?\` + path)
}

func windowsLocalDaemonStateRootDACL(ownerSID string) string {
	return windowssecurity.OwnerFullControlDirectoryDACL(ownerSID)
}

func secureWindowsFile(path, ownerSID string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidRequest
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrInvalidRequest
	}
	if ownerSID != "" {
		return applyWindowsACL(path, ownerSID, false)
	}
	return nil
}
func applyWindowsACL(path, ownerSID string, directory bool) error {
	flags := ""
	if directory {
		flags = "OICI"
	}
	access := "D:P(A;" + flags + ";FA;;;SY)(A;" + flags + ";FA;;;BA)"
	if ownerSID != "" {
		access += "(A;" + flags + ";FA;;;" + ownerSID + ")"
	}
	return applyWindowsDACL(path, access)
}

func applyWindowsDACL(path, access string) (resultErr error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
		if err == nil {
			err = ErrInvalidRequest
		}
		return err
	}
	pathUTF16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	flags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if info.IsDir() {
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	handle, err := windows.CreateFile(pathUTF16, windows.READ_CONTROL|windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return err
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, windows.CloseHandle(handle))
	}()
	var information windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &information); err != nil {
		return err
	}
	isDirectory := information.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if information.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || isDirectory != info.IsDir() {
		return ErrInvalidRequest
	}
	descriptor, err := windows.SecurityDescriptorFromString(access)
	if err != nil {
		return err
	}
	absoluteDescriptor, err := descriptor.ToAbsolute()
	if err != nil {
		return err
	}
	dacl, _, err := absoluteDescriptor.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return err
	}
	runtime.KeepAlive(absoluteDescriptor)
	if matched, err := windowssecurity.CheckProtectedHandleDACLMatches(handle, access); err != nil || !matched {
		return hostInstallFailure("validate rewritten Windows object protected DACL", ErrInvalidRequest, err)
	}
	return nil
}

// repairWindowsTreeACL gives the enrolled owner a user-writable state tree. The privileged rewrite works on
// handles only: the root is pinned (no reparse point, final path checked), and each entry is opened without
// following reparse points, must resolve under the pinned root and, if a file, have one link before its DACL and
// owner are set through that handle, so swapping an entry for a link never redirects the chown.
func repairWindowsTreeACL(root, ownerSID string) (resultErr error) {
	if !safeAbsolute(root) || !validSID(ownerSID) {
		return ErrInvalidRequest
	}
	owner, err := windows.StringToSid(ownerSID)
	if err != nil {
		return ErrInvalidRequest
	}
	handle, err := openWindowsLocalDaemonStateObject(root, true)
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	defer func() {
		resultErr = withCleanup("Windows installation cleanup failed", resultErr, windows.CloseHandle(handle))
	}()
	rootFinal, err := windowsFinalPath(handle)
	if err != nil || !strings.EqualFold(rootFinal, windowsExpectedFinalPath(root)) {
		return errors.Join(err, ErrInvalidRequest)
	}
	return repairWindowsTreeHandles(root, handle, owner, windowssecurity.OwnerFullControlDirectoryDACL(ownerSID))
}
func isAdministrator() bool { allowed, err := checkAdministrator(); return err == nil && allowed }
func checkAdministrator() (allowed bool, resultErr error) {
	token, err := windowssecurity.OpenEffectiveToken()
	if err != nil {
		return false, err
	}
	defer func() {
		resultErr = withCleanup("Windows administrator token cleanup failed", resultErr, token.Close())
	}()
	return token.IsElevated(), nil
}

// verifyWindowsRollbackBinary binds recovery to its recorded bytes and keeps
// signed update recovery subject to current publisher revocation/floor policy.
func verifyWindowsRollbackBinary(ctx context.Context, config WindowsRuntimeConfig, layout service.Layout, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if config.RollbackSource == nil {
		return ErrInvalidRequest
	}
	if err := secureWindowsFile(path, ""); err != nil {
		return err
	}
	if err := config.RollbackSource.Verify(path); err != nil {
		return err
	}
	if config.RollbackSource.Distribution == installsource.Custom {
		return nil
	}
	if err := verifyWindowsInstalledBinary(ctx, path, config.RollbackSource.Architecture); err != nil {
		return err
	}
	if config.RollbackSigned {
		source := workerupdate.TUFSource{RepositoryURL: config.Artifact.RepositoryURL, StateRoot: filepath.Join(layout.UpdateStateRoot, "tuf")}
		if err := source.AuthorizeRecovery(ctx, config.RollbackSource.Version, "windows", config.RollbackSource.Architecture); err != nil {
			return err
		}
		return ctx.Err()
	}
	return nil
}

func windowsInstallPhaseMessage(phase string) string {
	switch phase {
	case "prepare Paperboat machine state":
		return "prepare Paperboat machine state"
	case "install Paperboat machine guard":
		return "install Paperboat machine guard"
	case "register Paperboat command path":
		return "register Paperboat command path"
	case "prepare Paperboat release slots":
		return "prepare Paperboat release slots"
	case "prepare Paperboat user state":
		return "prepare Paperboat user state"
	case "repair Paperboat user-state permissions":
		return "repair Paperboat user-state permissions"
	case "stop config worker for activation":
		return "stop config worker for activation"
	case "stop Paperboat Windows services for activation":
		return "stop Paperboat Windows services for activation"
	case "release Paperboat OpenSSH service for activation":
		return "release Paperboat OpenSSH service for activation"
	case "terminate stale Paperboat runtime processes":
		return "terminate stale Paperboat runtime processes"
	case "stage verified Paperboat runtime":
		return "stage verified Paperboat runtime"
	case "prepare Paperboat host token":
		return "prepare Paperboat host token"
	case "write Paperboat runtime configuration":
		return "write Paperboat runtime configuration"
	case "install Paperboat Windows services":
		return "install Paperboat Windows services"
	default:
		return "Paperboat installation operation failed"
	}
}

func windowsColdRoleInstallers(layout service.Layout) ([]*service.Installer, error) {
	hostd, updater, daemon, err := windowsRoleInstallers(layout, true)
	if err != nil {
		return nil, err
	}
	roles := []*service.Installer{hostd, updater, daemon}
	root, err := WindowsInstanceRoot(layout.Instance)
	if err != nil {
		return nil, err
	}
	for _, kind := range []string{service.HostKind, service.ConfigKind} {
		argument := "__runtime-host-service"
		if kind == service.ConfigKind {
			argument = "__runtime-config"
		}
		i, err := service.NewPending(service.Config{Platform: "windows", Kind: kind, Instance: layout.Instance, ConfigRoot: root, Executable: layout.Binary, User: "Paperboat", Group: "Paperboat", Arguments: []string{"daemon", argument, "--instance", layout.Instance}, Controller: service.WindowsController{}})
		if err != nil {
			return nil, err
		}
		roles = append(roles, i)
	}
	return roles, nil
}
