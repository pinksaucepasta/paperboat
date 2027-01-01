//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/ownedpaths"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	windowsUninstallPlanSchema   = "paperboat.windows-uninstall-plan/v1"
	windowsUninstallStatusSchema = "paperboat.windows-uninstall-status/v1"
)

var errUnrecoverableWindowsHelperRecord = errors.New("unrecoverable prior Windows uninstall helper record")

// purgeWindowsHostRuntime removes the installation (hostinstall.UninstallReportingRestart: both services, the installed pb.exe's
// processes, ProgramData\Paperboat); a variable for tests.
var purgeWindowsHostRuntime = func(ctx context.Context, _ string) error { return hostinstall.UninstallReportingRestart(ctx) }

// platformRuntimeUninstall removes the installation from the installed pb.exe; the helper removes what that one holds open.
var platformRuntimeUninstall = hostinstall.UninstallBeforeHelper

type windowsUninstallPlan struct {
	Schema           string    `json:"schema"`
	SupportReference string    `json:"support_reference"`
	ProcessIDs       []uint32  `json:"process_ids"`
	StatusPath       string    `json:"status_path"`
	InboxPaths       []string  `json:"inbox_paths"`
	OwnerSID         string    `json:"owner_sid"`
	OwnerProfile     string    `json:"owner_profile"`
	UserStatePaths   []string  `json:"user_state_paths"`
	CreatedAt        time.Time `json:"created_at"`
	ExpiresAt        time.Time `json:"expires_at"`
}

type windowsUninstallStatus struct {
	Schema string `json:"schema"`
	State  string `json:"state"`
	// RemovalAtRestart qualifies "completed": files that were still in use are registered with Windows for
	// deletion at the next restart; everything else is gone.
	RemovalAtRestart bool `json:"removal_at_restart,omitempty"`
	// Leftover lists empty directories another process held open, so they were left in place; only with "completed".
	Leftover    []string                         `json:"leftover,omitempty"`
	Failure     *windowsUninstallFailureMetadata `json:"failure,omitempty"`
	UpdatedAt   time.Time                        `json:"updated_at"`
	CompletedAt time.Time                        `json:"completed_at,omitempty"`
}

// Only producer-owned fault metadata crosses the process boundary. Native
// errno remains metadata from the helper platform, never a local syscall error.
type windowsUninstallFailureMetadata struct {
	CleanupOperations []string `json:"cleanup_operations,omitempty"`
	Cause             string   `json:"cause"`
	Errno             int      `json:"errno,omitempty"`
	// Detail names the steps that failed and why, without file paths (hostinstall.FailureDetail). The status
	// file is the only thing left of the helper, and a cause class alone did not say what failed.
	Detail           string `json:"detail,omitempty"`
	SupportReference string `json:"support_reference"`
}

type windowsUninstallFailure struct {
	cause     error
	reference string
}

func (windowsUninstallFailure) Error() string {
	return "Windows uninstall could not confirm its cleanup helper completed. Some installation changes may have completed; check pb status and retry pb uninstall."
}
func (e windowsUninstallFailure) Unwrap() error { return e.cause }
func (e windowsUninstallFailure) windowsUninstallFailureOwnership() (string, bool) {
	return e.reference, false
}

type windowsUninstallRemoteFailure struct {
	metadata windowsUninstallFailureMetadata
}

func (windowsUninstallRemoteFailure) Error() string { return (windowsUninstallFailure{}).Error() }
func (e windowsUninstallRemoteFailure) windowsUninstallFailureOwnership() (string, bool) {
	return e.metadata.SupportReference, true
}
func (e windowsUninstallRemoteFailure) DiagnosticCause() string { return e.metadata.Cause }
func (e windowsUninstallRemoteFailure) DiagnosticErrno() int    { return e.metadata.Errno }

func windowsUninstallStatusValue(ctx context.Context, state string, cause error) windowsUninstallStatus {
	value := windowsUninstallStatus{Schema: windowsUninstallStatusSchema, State: state, UpdatedAt: time.Now().UTC()}
	if cause != nil {
		fault := errorreport.ProjectFault(ctx, "paperboat-cli", "lifecycle", "component_shutdown", "service_failed", cause)
		value.Failure = &windowsUninstallFailureMetadata{Cause: fault.Cause, Errno: fault.Errno, SupportReference: fault.SupportReference, CleanupOperations: uninstallCleanupOperations(cause), Detail: hostinstall.FailureDetail(cause)}
	}
	if state == "completed" || state == "failed" || state == "timed_out" {
		value.CompletedAt = value.UpdatedAt
	}
	return value
}

// Windows uninstall has one original-cause owner in each process. The helper's
// final command owns its exception; a parent reads only the observed metadata.
func windowsUninstallLocalFailure(reference string, causes ...error) error {
	cause := errors.Join(causes...)
	if cause == nil {
		return nil
	}
	return windowsUninstallFailure{cause: cause, reference: reference}
}

// removePlatformProductInstallation hands cleanup to a protected helper before
// the calling executable or its user state can be removed. The helper runs the
// same unified pb executable with an internal completion argument, so it never
// depends on a separate installer or cleanup binary.
func removePlatformProductInstallation(ctx context.Context, command *cobra.Command, helper *platformUninstallHelper, inboxPaths []string, output io.Writer) (string, error) {
	if ctx == nil || output == nil {
		return "", errors.New("invalid Windows uninstall handoff")
	}
	paths, err := userPaperboatRemovalPaths(command)
	if err != nil {
		return "", err
	}
	statusPath, err := launchWindowsUninstallHelper(ctx, helper, inboxPaths, platformUserRemovalRoots(paths))
	if err != nil {
		return "", err
	}
	if _, err := fmt.Fprintf(output, "Windows uninstall is continuing in the elevated cleanup helper. Completion status: %s\n", statusPath); err != nil {
		return statusPath, windowsUninstallNoticeFailure{cause: err}
	}
	return statusPath, nil
}

type windowsUninstallNoticeFailure struct{ cause error }

func (windowsUninstallNoticeFailure) Error() string {
	return "Windows uninstall helper started, but its completion status could not be reported"
}

func (e windowsUninstallNoticeFailure) Unwrap() error { return e.cause }

func platformUninstallSuccessMessage() string {
	return "Windows cleanup was started. Removal continues after this command exits."
}

func platformProductHandoffRequired() bool { return true }

// platformUninstallPreflight refuses before anything is stopped or removed when the cleanup helper could not be started
// later (a Task Scheduler job denies the launch).
var platformUninstallPreflight = elevation.DetachedLaunchRefused

// platformUserRemovalRoots leaves out what is in statedir.Base(): the system runtime step removes all of it. The helper
// removes only what is in the owner's profile and refuses any other path.
func platformUserRemovalRoots(paths []string) []string {
	return slices.DeleteFunc(paths, func(path string) bool { return ownedpaths.Within(statedir.Base(), path) })
}

// keptOpenSSHRecord is where pairing records that it installed Microsoft OpenSSH; a variable so tests can point it
// elsewhere.
var keptOpenSSHRecord = func() string { return windowsopenssh.DefaultConfig(nil).InstallRecordPath }

// platformKeptOpenSSH returns where OpenSSH stays installed when Paperboat installed it at pairing. Uninstall keeps it
// (other programs may use it by then) and says so; read before the helper removes Paperboat's machine state.
func platformKeptOpenSSH() (string, bool) {
	record, ok := windowsopenssh.ReadInstallRecord(keptOpenSSHRecord())
	return record.InstallRoot, ok
}

func platformRequiresConfirmedDaemonStop() bool { return true }

// platformUninstallHelper is the cleanup helper's own copy of this pb.exe, made before any uninstall step: the system
// runtime step removes C:\Program Files\Paperboat, the folder the installed pb.exe (the usual pb uninstall) runs from.
type platformUninstallHelper struct {
	directory, path string
	err             error // why the copy could not be made; the product step reports it
	launched        bool  // the helper runs from directory: it stays
}

func stagePlatformUninstallHelper(ctx context.Context) *platformUninstallHelper {
	helper := &platformUninstallHelper{}
	identifierBytes := make([]byte, 16)
	executable, err := windowsUninstallDependenciesOf(ctx).executable()
	if err == nil {
		_, err = io.ReadFull(rand.Reader, identifierBytes)
	}
	if err != nil {
		helper.err = uninstallHelperCopyFailure{err: err}
		return helper
	}
	helper.directory = filepath.Join(windowsUninstallDependenciesOf(ctx).root(), hex.EncodeToString(identifierBytes))
	helper.path = filepath.Join(helper.directory, "paperboat-uninstall-helper.exe")
	err = asWindowsUninstallUser(func() error {
		if err := recoverExpiredWindowsUninstallHelpers(ctx); err != nil {
			return err
		}
		if err := os.MkdirAll(helper.directory, 0o700); err != nil {
			return err
		}
		if err := protectWindowsUninstallPath(helper.directory, true); err != nil {
			return err
		}
		return copyWindowsUninstallHelper(executable, helper.path)
	})
	if err != nil {
		helper.discardUnlessLaunched()
		helper.err = uninstallHelperCopyFailure{err: err}
	}
	return helper
}

// discardUnlessLaunched removes the staged copy when no helper runs from it (uninstall stopped before the handoff).
func (helper *platformUninstallHelper) discardUnlessLaunched() {
	if helper.launched {
		return
	}
	if helper.directory != "" {
		_ = asWindowsUninstallUser(func() error { return os.RemoveAll(helper.directory) })
	}
	_ = hostinstall.RemoveSetAsideAtRestart() // no helper will: the uninstall itself already failed and said so
}

func launchWindowsUninstallHelper(ctx context.Context, helper *platformUninstallHelper, inboxPaths, userStatePaths []string) (statusPath string, result error) {
	reference := supportref.FromContext(ctx)
	if reference == "" {
		reference = supportref.New()
		ctx = supportref.WithContext(ctx, reference)
	}
	defer func() {
		if result != nil {
			if _, remote := result.(windowsUninstallRemoteFailure); !remote {
				result = windowsUninstallLocalFailure(reference, result)
			}
		}
	}()
	if helper.err != nil {
		return "", helper.err
	}
	directory, helperPath := helper.directory, helper.path
	planPath := filepath.Join(directory, "plan.json")
	processIDs := []uint32{uint32(os.Getpid())}
	if parent := installedWindowsParentPID(); parent != 0 {
		processIDs = append(processIDs, parent)
	}
	now := time.Now().UTC()
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return "", windowsUninstallLocalFailure(reference, err, errors.New("resolve Windows uninstall owner"))
	}
	profile, err := windows.GetCurrentThreadEffectiveToken().GetUserProfileDirectory()
	if err != nil {
		return "", err
	}
	statusPath = filepath.Join(directory, "status.json")
	plan := windowsUninstallPlan{Schema: windowsUninstallPlanSchema, SupportReference: reference, ProcessIDs: processIDs, StatusPath: statusPath, InboxPaths: append([]string(nil), inboxPaths...), OwnerSID: user.User.Sid.String(), OwnerProfile: profile, UserStatePaths: userStatePaths, CreatedAt: now, ExpiresAt: now.Add(elevation.PurgeDuration)}
	keepDirectory := false
	defer func() {
		helper.launched = keepDirectory
		if !keepDirectory {
			result = errors.Join(result, asWindowsUninstallUser(func() error { return os.RemoveAll(directory) }))
		}
	}()
	if err := asWindowsUninstallUser(func() error {
		if err := writeProtectedWindowsUninstallJSON(planPath, plan); err != nil {
			return err
		}
		return writeProtectedWindowsUninstallJSON(statusPath, windowsUninstallStatus{Schema: windowsUninstallStatusSchema, State: "scheduled", UpdatedAt: now})
	}); err != nil {
		return "", err
	}
	if err := elevation.LaunchDetached(ctx, helperPath, []string{"__complete-uninstall", "--plan", planPath}); err != nil {
		if helperStartedDespite(ctx, helperPath) {
			keepDirectory = true // the helper runs from this directory and holds status.json: removing it fails, the helper finishes
			return statusPath, nil
		}
		statusErr := writeWindowsUninstallStatus(statusPath, windowsUninstallStatusValue(ctx, "failed", err))
		return "", errors.Join(err, statusErr)
	}
	keepDirectory = true
	if err := waitForWindowsUninstallHandoff(ctx, statusPath); err != nil {
		if pendingWindowsUninstallHandoff(ctx, err, helperPath) {
			return statusPath, nil // started, only slow to acknowledge: the pending contract below
		}
		return "", err
	}
	return statusPath, nil
}

// helperStartedDespite reports a helper image that is running from its directory although the launch reported an
// error: the launch worked, so the uninstall is pending, not failed, and its directory must not be removed.
func helperStartedDespite(ctx context.Context, helperPath string) bool {
	running, err := windowsUninstallDependenciesOf(ctx).helperIsRunning(helperPath)
	return err == nil && running
}

// pendingWindowsUninstallHandoff reports a handoff that ran out of time while its helper is alive. Windows certifies
// the start of the cleanup, not its completion ("Windows cleanup was started..."); a helper that is slow to write its
// acknowledgement (UAC consent, a loaded machine) goes on and completes, and the CLI had exited 1 for it although
// status.json later read completed. A helper that is gone, or any other failure, stays one.
func pendingWindowsUninstallHandoff(ctx context.Context, waitErr error, helperPath string) bool {
	if !errors.Is(waitErr, context.DeadlineExceeded) {
		return false
	}
	running, err := windowsUninstallDependenciesOf(ctx).helperIsRunning(helperPath)
	return err == nil && running
}

func recoverExpiredWindowsUninstallHelpers(ctx context.Context) error {
	edges := windowsUninstallDependenciesOf(ctx)
	root := edges.root()
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return windowsUninstallLocalFailure("", err)
	}
	if info, err := os.Lstat(root); err != nil {
		return windowsUninstallLocalFailure("", err)
	} else if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid prior Windows uninstall helper root")
	}
	rootPointer, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return errors.New("invalid prior Windows uninstall helper root")
	}
	if attributes, err := windows.GetFileAttributes(rootPointer); err != nil {
		return windowsUninstallLocalFailure("", err)
	} else if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("invalid prior Windows uninstall helper root")
	}
	var result error
	for _, entry := range entries {
		if !entry.IsDir() || !isWindowsUninstallIdentifier(entry.Name()) {
			continue
		}
		directory := filepath.Join(root, entry.Name())
		if err := recoverExpiredWindowsUninstallHelper(edges, directory); err != nil {
			if errors.Is(err, errUnrecoverableWindowsHelperRecord) {
				continue
			}
			result = errors.Join(result, err)
		}
	}
	return result
}

func recoverExpiredWindowsUninstallHelper(edges windowsUninstallDependencies, directory string) error {
	info, err := os.Lstat(directory)
	if err != nil {
		return windowsUninstallLocalFailure("", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: invalid entry", errUnrecoverableWindowsHelperRecord)
	}
	directoryPointer, err := windows.UTF16PtrFromString(directory)
	if err != nil {
		return fmt.Errorf("%w: invalid entry", errUnrecoverableWindowsHelperRecord)
	}
	if attributes, err := windows.GetFileAttributes(directoryPointer); err != nil {
		return windowsUninstallLocalFailure("", err)
	} else if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%w: invalid entry", errUnrecoverableWindowsHelperRecord)
	}
	sddl, err := uninstallWindowsSDDLDetailed()
	if err != nil {
		return err
	}
	expectedDirectoryDACL := strings.ReplaceAll(sddl, "(A;;", "(A;OICI;")
	matches, err := windowssecurity.CheckProtectedDACLMatches(directory, expectedDirectoryDACL)
	if err != nil {
		return windowsUninstallLocalFailure("", err)
	}
	if !matches {
		return fmt.Errorf("%w: invalid directory permissions", errUnrecoverableWindowsHelperRecord)
	}
	planPath := filepath.Join(directory, "plan.json")
	statusPath := filepath.Join(directory, "status.json")
	helperPath := filepath.Join(directory, "paperboat-uninstall-helper.exe")
	entries, err := os.ReadDir(directory)
	if err != nil {
		return windowsUninstallLocalFailure("", err)
	}
	if len(entries) == 0 {
		return os.Remove(directory)
	}
	if len(entries) != 3 {
		return fmt.Errorf("%w: invalid contents", errUnrecoverableWindowsHelperRecord)
	}
	allowed := map[string]bool{"plan.json": true, "status.json": true, "paperboat-uninstall-helper.exe": true}
	for _, entry := range entries {
		if entry.IsDir() || !allowed[strings.ToLower(entry.Name())] {
			return fmt.Errorf("%w: invalid contents", errUnrecoverableWindowsHelperRecord)
		}
	}
	for _, path := range []string{planPath, statusPath, helperPath} {
		matches, err := windowssecurity.CheckProtectedDACLMatches(path, sddl)
		if err != nil {
			return windowsUninstallLocalFailure("", err)
		}
		if !matches {
			return fmt.Errorf("%w: invalid permissions", errUnrecoverableWindowsHelperRecord)
		}
		pathInfo, err := os.Lstat(path)
		if err != nil {
			return windowsUninstallLocalFailure("", err)
		}
		if !pathInfo.Mode().IsRegular() || pathInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: invalid contents", errUnrecoverableWindowsHelperRecord)
		}
		pathPointer, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return fmt.Errorf("%w: invalid contents", errUnrecoverableWindowsHelperRecord)
		}
		if attributes, err := windows.GetFileAttributes(pathPointer); err != nil {
			return windowsUninstallLocalFailure("", err)
		} else if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("%w: invalid contents", errUnrecoverableWindowsHelperRecord)
		}
	}
	plan, err := readExpiredWindowsUninstallPlan(planPath, statusPath)
	if err != nil {
		return windowsUninstallLocalFailure("", err)
	}
	for _, processID := range plan.ProcessIDs {
		running, err := edges.processIsRunning(processID)
		if err != nil {
			return windowsUninstallLocalFailure("", err)
		}
		if running {
			return fmt.Errorf("%w: prior helper is still active", errUnrecoverableWindowsHelperRecord)
		}
	}
	running, err := edges.helperIsRunning(helperPath)
	if err != nil {
		return windowsUninstallLocalFailure("", err)
	}
	if running {
		return fmt.Errorf("%w: prior helper is still active", errUnrecoverableWindowsHelperRecord)
	}
	for _, path := range []string{planPath, statusPath, helperPath} {
		if err := os.Remove(path); err != nil {
			return windowsUninstallLocalFailure("", err)
		}
	}
	if err := os.Remove(directory); err != nil {
		return windowsUninstallLocalFailure("", err)
	}
	return nil
}

func readExpiredWindowsUninstallPlan(planPath, statusPath string) (windowsUninstallPlan, error) {
	var plan windowsUninstallPlan
	encoded, err := readProtectedWindowsUninstallFile(planPath, "invalid prior Windows uninstall helper plan")
	if err != nil {
		return plan, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var extra any
	if err := decoder.Decode(&plan); err != nil {
		return plan, windowsUninstallLocalFailure("", err)
	}
	if err := decoder.Decode(&extra); err != io.EOF {
		return plan, windowsUninstallLocalFailure("", errors.New("invalid protected Windows uninstall plan"), err)
	}
	if plan.Schema != windowsUninstallPlanSchema || !supportref.Valid(plan.SupportReference) || len(plan.ProcessIDs) < 1 || len(plan.ProcessIDs) > 2 || !strings.EqualFold(plan.StatusPath, statusPath) || plan.CreatedAt.IsZero() || plan.ExpiresAt.Sub(plan.CreatedAt) != elevation.PurgeDuration || !time.Now().UTC().After(plan.ExpiresAt) {
		return windowsUninstallPlan{}, errors.New("invalid prior Windows uninstall helper plan")
	}
	for _, processID := range plan.ProcessIDs {
		if processID == 0 {
			return windowsUninstallPlan{}, errors.New("invalid prior Windows uninstall helper plan")
		}
	}
	for _, path := range plan.InboxPaths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.VolumeName(path)+`\` == path {
			return windowsUninstallPlan{}, errors.New("invalid prior Windows uninstall helper plan")
		}
	}
	status, err := readWindowsUninstallStatus(statusPath)
	if err != nil || status.UpdatedAt.After(time.Now().UTC().Add(time.Minute)) {
		return windowsUninstallPlan{}, errors.New("invalid prior Windows uninstall helper status")
	}
	switch status.State {
	case "scheduled", "waiting_for_parent", "removing", "completed", "failed", "timed_out":
	default:
		return windowsUninstallPlan{}, errors.New("invalid prior Windows uninstall helper status")
	}
	return plan, nil
}

func isWindowsUninstallIdentifier(value string) bool {
	if len(value) != 32 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func isWindowsProcessRunning(processID uint32) (bool, error) {
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, processID)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(handle)
	result, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return false, err
	}
	switch result {
	case windows.WAIT_OBJECT_0:
		return false, nil
	case uint32(windows.WAIT_TIMEOUT):
		return true, nil
	default:
		return false, fmt.Errorf("inspect process %d returned %d", processID, result)
	}
}

func windowsExecutableIsRunning(path string) (bool, error) {
	// Recorded process IDs are the primary ownership fence. Query all pb.exe
	// images as a second fence against a stale or incomplete legacy plan.
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		handle, openErr := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if openErr != nil {
			if strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(path)) {
				return false, openErr
			}
			continue
		}
		buffer := make([]uint16, 32768)
		size := uint32(len(buffer))
		queryErr := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size)
		windows.CloseHandle(handle)
		if queryErr != nil && strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(path)) {
			return false, queryErr
		}
		if queryErr == nil && strings.EqualFold(windows.UTF16ToString(buffer[:size]), path) {
			return true, nil
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return false, err
	}
	return false, nil
}

func platformUninstallHelperCommand() *cobra.Command {
	command := &cobra.Command{
		Use:    "__complete-uninstall",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			planPath, err := command.Flags().GetString("plan")
			if err != nil {
				return err
			}
			return runWindowsUninstallHelper(command.Context(), planPath)
		},
		SilenceUsage: true, SilenceErrors: true,
	}
	command.Flags().String("plan", "", "protected uninstall plan")
	return command
}

func runWindowsUninstallHelper(ctx context.Context, planPath string) (result error) {
	if !elevation.IsCurrentProcessElevated() {
		return elevation.ErrNotElevated
	}
	plan, err := readWindowsUninstallPlan(ctx, planPath)
	if err != nil {
		return err
	}
	ctx = supportref.WithContext(ctx, plan.SupportReference)
	defer func() { result = windowsUninstallLocalFailure(plan.SupportReference, result) }()
	scheduleWindowsUninstallDirectoryRemovalObserved(ctx, filepath.Dir(planPath))
	status := func(state string, statusErr error) error {
		return writeWindowsUninstallStatus(plan.StatusPath, windowsUninstallStatusValue(ctx, state, statusErr))
	}
	if err := status("waiting_for_parent", nil); err != nil {
		return err
	}
	deadline := plan.ExpiresAt
	for _, processID := range plan.ProcessIDs {
		if err := waitForWindowsProcess(ctx, processID, deadline); err != nil {
			state := "failed"
			if errors.Is(err, context.DeadlineExceeded) {
				state = "timed_out"
			}
			return errors.Join(err, status(state, err))
		}
	}
	if err := status("removing", nil); err != nil {
		return err
	}
	cleanupCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	// The helper owns cleanup until its context-aware operations finish. Do not
	// detach a worker on deadline and discard its eventual original failure.
	var leftovers []string
	result = performWindowsSystemUninstall(cleanupCtx, plan.OwnerSID, plan.InboxPaths)
	// The exact sentinel only: joined with any failure it is a failure.
	atRestart := result == hostinstall.ErrRemovalAtRestart
	if atRestart {
		result = nil
	}
	if result == nil {
		// The credential directory is user-writable like the state paths: removed as the user, never as an administrator.
		result = windowssecurity.WithUnelevatedToken(config.PurgeCredentialStore)
		for _, path := range plan.UserStatePaths {
			result = errors.Join(result, retryWindowsRemoval(cleanupCtx, plan.OwnerProfile, path, plan.InboxPaths, &leftovers))
		}
	}
	if cleanupCtx.Err() != nil {
		result = errors.Join(result, cleanupCtx.Err(), context.Cause(cleanupCtx))
	}

	if result != nil {
		state := "failed"
		if errors.Is(result, context.DeadlineExceeded) {
			state = "timed_out"
		}
		return errors.Join(result, status(state, result))
	}
	completed := windowsUninstallStatusValue(ctx, "completed", nil)
	completed.RemovalAtRestart = atRestart
	completed.Leftover = leftovers
	if err := windowsUninstallDependenciesOf(ctx).removeHelperDirectory(ctx, filepath.Dir(planPath)); err != nil {
		errorreport.Current().ObserveFailure(ctx, "paperboat-cli", "lifecycle", "component_shutdown", "service_failed", err)
		completed.Leftover = append(completed.Leftover, filepath.Dir(planPath)) // until the next sign-in
	}
	if err := writeWindowsUninstallStatus(plan.StatusPath, completed); err != nil {
		return err
	}
	return asWindowsUninstallUser(func() error { return os.Remove(planPath) })
}

func performWindowsSystemUninstall(ctx context.Context, ownerSID string, _ []string) error {
	// Purge owns service shutdown, account payload retries and the leftover
	// inventory. Keep its failure as the gate for deleting user credentials;
	// never run a second unauthenticated directory removal after it rejects.
	return performWindowsRegisteredCleanup(ctx, ownerSID)
}

func performWindowsRegisteredCleanup(ctx context.Context, ownerSID string) error {
	// The installed unified executable owns the host runtime directly. Purge
	// that runtime before removing the installation root; no split cleanup
	// action is needed.
	return purgeWindowsHostRuntime(ctx, ownerSID)
}

func readWindowsUninstallPlan(ctx context.Context, planPath string) (windowsUninstallPlan, error) {
	var plan windowsUninstallPlan
	helperPath, helperErr := windowsUninstallDependenciesOf(ctx).executable()
	if helperErr != nil {
		return plan, windowsUninstallLocalFailure("", helperErr)
	}
	if !filepath.IsAbs(planPath) || !strings.EqualFold(filepath.Base(planPath), "plan.json") || !strings.EqualFold(filepath.Dir(planPath), filepath.Dir(helperPath)) {
		return plan, errors.New("invalid protected Windows uninstall plan")
	}
	var encoded []byte
	if err := asWindowsUninstallUser(func() (err error) {
		encoded, err = readProtectedWindowsUninstallFile(planPath, "invalid protected Windows uninstall plan")
		return err
	}); err != nil {
		return plan, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(encoded)))
	decoder.DisallowUnknownFields()
	var extra any
	if err := decoder.Decode(&plan); err != nil {
		return plan, windowsUninstallLocalFailure("", err)
	}
	if err := decoder.Decode(&extra); err != io.EOF {
		return plan, windowsUninstallLocalFailure("", errors.New("invalid protected Windows uninstall plan"), err)
	}
	if plan.Schema != windowsUninstallPlanSchema || !supportref.Valid(plan.SupportReference) || len(plan.ProcessIDs) < 1 || len(plan.ProcessIDs) > 2 || !filepath.IsAbs(plan.StatusPath) || !strings.EqualFold(filepath.Dir(plan.StatusPath), filepath.Dir(planPath)) || !strings.EqualFold(filepath.Base(plan.StatusPath), "status.json") || plan.CreatedAt.IsZero() || plan.ExpiresAt.IsZero() || plan.ExpiresAt.Sub(plan.CreatedAt) != elevation.PurgeDuration || time.Now().UTC().After(plan.ExpiresAt) {
		return windowsUninstallPlan{}, errors.New("invalid protected Windows uninstall plan")
	}
	for _, processID := range plan.ProcessIDs {
		if processID == 0 || processID == uint32(os.Getpid()) {
			return windowsUninstallPlan{}, errors.New("invalid protected Windows uninstall plan")
		}
	}
	for _, path := range plan.InboxPaths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.VolumeName(path)+`\` == path {
			return windowsUninstallPlan{}, errors.New("invalid protected Windows uninstall plan")
		}
	}
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	profile, profileErr := windows.GetCurrentThreadEffectiveToken().GetUserProfileDirectory()
	if err != nil || profileErr != nil || user == nil || user.User.Sid == nil || plan.OwnerSID != user.User.Sid.String() || !strings.EqualFold(filepath.Clean(plan.OwnerProfile), filepath.Clean(profile)) || len(plan.UserStatePaths) == 0 || len(plan.UserStatePaths) > 32 {
		return windowsUninstallPlan{}, errors.New("Windows uninstall user ownership could not be proven")
	}
	for _, path := range plan.UserStatePaths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || ownedpaths.FilesystemRoot(path) {
			return windowsUninstallPlan{}, errors.New("invalid Windows uninstall user state path")
		}
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return windowsUninstallPlan{}, err
		}
		matches, err := windowssecurity.CheckOwnerMatchesSID(path, user.User.Sid)
		// Elevated Windows processes create default Paperboat state under the
		// user's profile with an Administrators owner. That is a trusted creator,
		// but does not authorize system-owned paths outside this exact profile or
		// arbitrary directories within it. Keep the Paperboat namespace bound.
		if err == nil && !matches {
			relative, relErr := filepath.Rel(profile, path)
			if relErr == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				inPaperboat := false
				for _, component := range strings.Split(filepath.ToSlash(relative), "/") {
					if strings.EqualFold(component, "paperboat") {
						inPaperboat = true
						break
					}
				}
				if !inPaperboat {
					return windowsUninstallPlan{}, errors.New("Windows uninstall user state ownership could not be proven")
				}
				for _, kind := range []windows.WELL_KNOWN_SID_TYPE{windows.WinBuiltinAdministratorsSid, windows.WinLocalSystemSid} {
					trusted, sidErr := windows.CreateWellKnownSid(kind)
					if sidErr != nil {
						return windowsUninstallPlan{}, sidErr
					}
					matches, err = windowssecurity.CheckOwnerMatchesSID(path, trusted)
					if err != nil || matches {
						break
					}
				}
			}
		}
		if err != nil || !matches {
			return windowsUninstallPlan{}, errors.New("Windows uninstall user state ownership could not be proven")
		}
	}
	return plan, nil
}

func waitForWindowsUninstallHandoff(ctx context.Context, statusPath string) error {
	// This is a startup acknowledgement, not the five-minute teardown itself.
	// A caller without a deadline must still regain control if startup stalls.
	ctx, cancel := context.WithTimeout(ctx, timingsOf(ctx).windowsHandoff)
	defer cancel()
	var readErr error
	for {
		status, err := windowsUninstallDependenciesOf(ctx).readStatus(statusPath)
		if err != nil {
			// The helper (SYSTEM) replaces status.json while this reads it: an open that hits a sharing violation
			// or half a file is not a verdict. Keep reading until the acknowledgement or the timeout; a file
			// that stays unreadable or invalid fails with its own error when time runs out.
			readErr = err
			select {
			case <-ctx.Done():
				return windowsUninstallLocalFailure("", readErr, ctx.Err(), context.Cause(ctx))
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		readErr = nil
		switch status.State {
		case "waiting_for_parent", "completed":
			return nil
		case "failed", "timed_out":
			if status.Failure == nil {
				return errors.New("invalid protected Windows uninstall failure")
			}
			return windowsUninstallRemoteFailure{metadata: *status.Failure}
		case "scheduled":
			running, err := windowsUninstallDependenciesOf(ctx).helperIsRunning(filepath.Join(filepath.Dir(statusPath), "paperboat-uninstall-helper.exe"))
			if err != nil {
				return windowsUninstallLocalFailure("", err)
			}
			if !running {
				return windowsUninstallLocalFailure("", errors.New("Windows uninstall helper exited before its startup acknowledgement"))
			}
		default:
			return errors.New("invalid protected Windows uninstall status")
		}
		select {
		case <-ctx.Done():
			return windowsUninstallLocalFailure("", ctx.Err(), context.Cause(ctx))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func readWindowsUninstallStatus(statusPath string) (windowsUninstallStatus, error) {
	var status windowsUninstallStatus
	const message = "invalid protected Windows uninstall status"
	if !filepath.IsAbs(statusPath) || !strings.EqualFold(filepath.Base(statusPath), "status.json") {
		return status, errors.New(message)
	}
	encoded, err := readProtectedWindowsUninstallFile(statusPath, message)
	if err != nil {
		return status, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&status); err != nil {
		return windowsUninstallStatus{}, windowsUninstallLocalFailure("", errors.New(message), err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return windowsUninstallStatus{}, windowsUninstallLocalFailure("", errors.New(message), err)
	}
	if status.Schema != windowsUninstallStatusSchema || status.UpdatedAt.IsZero() || status.RemovalAtRestart && status.State != "completed" || !validWindowsUninstallLeftover(status) {
		return windowsUninstallStatus{}, errors.New(message)
	}
	if failure := status.Failure; failure != nil {
		// WFP uses a bounded HRESULT facility instead of a 16-bit Win32 code.
		validErrno := failure.Errno >= 0 && (failure.Errno <= 65535 || failure.Errno >= 0x80320001 && failure.Errno <= 0x80320039)
		if !errorreport.ValidCause(failure.Cause) || !validErrno || !supportref.Valid(failure.SupportReference) || !validUninstallCleanupOperations(failure.CleanupOperations) || len(failure.Detail) > hostinstall.MaxFailureDetail || (status.State != "failed" && status.State != "timed_out") {
			return windowsUninstallStatus{}, errors.New(message)
		}
	}
	return status, nil
}

func readProtectedWindowsUninstallFile(path, message string) (encoded []byte, result error) {
	sddl, err := uninstallWindowsSDDLDetailed()
	if err != nil {
		return nil, windowsUninstallLocalFailure("", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, windowsUninstallLocalFailure("", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			result = windowsUninstallLocalFailure("", result, err)
			encoded = nil
		}
	}()
	// On the open file: a path that was checked first can name another file by the time it is opened.
	matches, err := windowssecurity.CheckProtectedHandleDACLMatches(windows.Handle(file.Fd()), sddl)
	if err != nil || !matches {
		return nil, windowsUninstallLocalFailure("", errors.New(message), err)
	}
	encoded, err = io.ReadAll(io.LimitReader(file, (64<<10)+1))
	if err != nil || len(encoded) > 64<<10 {
		return nil, windowsUninstallLocalFailure("", errors.New(message), err)
	}
	return encoded, nil
}

func uninstallWindowsSDDLDetailed() (string, error) {
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		return "", windowsUninstallLocalFailure("", err)
	}
	if user == nil || user.User.Sid == nil {
		return "", errors.New("resolve Windows uninstall owner")
	}
	return "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + user.User.Sid.String() + ")", nil
}

func protectWindowsUninstallPath(path string, directory bool) error {
	sddl, err := uninstallWindowsSDDLDetailed()
	if err != nil {
		return err
	}
	if directory {
		sddl = strings.ReplaceAll(sddl, "(A;;", "(A;OICI;")
	}
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func copyWindowsUninstallHelper(source, destination string) (result error) {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { result = windowsUninstallLocalFailure("", result, input.Close()) }()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	sourceDigest := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(output, sourceDigest), input)
	closeErr := output.Close()
	if copyErr != nil || closeErr != nil {
		return errors.Join(copyErr, closeErr)
	}
	if err := protectWindowsUninstallPath(destination, false); err != nil {
		return err
	}
	destinationFile, err := os.Open(destination)
	if err != nil {
		return err
	}
	destinationDigest := sha256.New()
	_, hashErr := io.Copy(destinationDigest, destinationFile)
	closeErr = destinationFile.Close()
	if hashErr != nil || closeErr != nil {
		return errors.Join(hashErr, closeErr)
	}
	if !bytes.Equal(sourceDigest.Sum(nil), destinationDigest.Sum(nil)) {
		return errors.New("copied Windows uninstall helper failed integrity verification")
	}
	return nil
}

// windowsUninstallStatusSeconds is how long the status file stays readable after the helper completed.
const windowsUninstallStatusSeconds = 30

// removeWindowsUninstallHelperDirectory has cmd.exe, as the user and without a window, remove the completed helper's directory once the
// helper ended, and then its parent when empty and its next-sign-in command. What fails is left to that command.
func removeWindowsUninstallHelperDirectory(ctx context.Context, directory string) error {
	return startWindowsUninstallDirectoryRemoval(ctx, directory, windowsUninstallStatusSeconds)
}

func startWindowsUninstallDirectoryRemoval(ctx context.Context, directory string, seconds int) error {
	if err := checkWindowsUninstallHelperDirectory(directory); err != nil {
		return err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	shell := filepath.Join(system, "cmd.exe")
	wait := func(seconds int) string { // ping waits a second between echoes; timeout.exe needs a console input
		return fmt.Sprintf(`"%s" -n %d 127.0.0.1 >nul`, filepath.Join(system, "ping.exe"), seconds+1)
	}
	script := fmt.Sprintf(`%[1]s & (for /l %%i in (1,1,30) do @if exist "%[2]s" (rd /s /q "%[2]s" 2>nul & if exist "%[2]s" %[3]s)) & if not exist "%[2]s" ("%[4]s" delete "HKCU\%[5]s" /v "%[6]s" /f >nul 2>&1 & rd "%[7]s" 2>nul)`,
		wait(seconds), directory, wait(1), filepath.Join(system, "reg.exe"), windowsUninstallDependenciesOf(ctx).runOnceKey, windowsUninstallRunOnceName(directory), filepath.Dir(directory))
	return hostinstall.StartUnelevated(shell, `"`+shell+`" /d /v:off /s /c "`+script+`"`)
}

func windowsUninstallRunOnceName(directory string) string {
	return "Paperboat Uninstall " + filepath.Base(directory)
}

// checkWindowsUninstallHelperDirectory refuses a directory that is not one pb created. The parent comes from the user's TEMP:
// inside the quotes cmd still expands %NAME% (and !NAME! when the user's registry turns on delayed expansion), and a quote would end
// the argument, so all three are refused.
func checkWindowsUninstallHelperDirectory(directory string) error {
	if !filepath.IsAbs(directory) || !strings.EqualFold(filepath.Base(filepath.Dir(directory)), "Paperboat Uninstall") || !isWindowsUninstallIdentifier(filepath.Base(directory)) || strings.ContainsAny(directory, `%!"`) {
		return errors.New("the Windows uninstall helper directory is not one pb created; its removal was not scheduled")
	}
	return nil
}

// scheduleWindowsUninstallDirectoryRemovalObserved leaves the removal of the helper directory to the user's next
// sign-in, for a helper that fails or is cut off (a completed one: removeWindowsUninstallHelperDirectory). Nothing is registered for deletion at restart: Windows does that as LocalSystem by path, and the
// directory is the user's to swap for a link.
func scheduleWindowsUninstallDirectoryRemovalObserved(ctx context.Context, directory string) {
	if err := asWindowsUninstallUser(func() error { return scheduleWindowsUninstallDirectoryRemoval(ctx, directory) }); err != nil {
		errorreport.Current().ObserveFailure(ctx, "paperboat-cli", "lifecycle", "component_shutdown", "service_failed", err)
	}
}

// scheduleWindowsUninstallDirectoryRemoval writes the command into the user's registry; callers run it as the
// user. The command runs as the user too, so it can remove only what the user could remove anyway.
func scheduleWindowsUninstallDirectoryRemoval(ctx context.Context, directory string) (result error) {
	if err := checkWindowsUninstallHelperDirectory(directory); err != nil {
		return err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	// RunOnce starts in the user's session, where a bare cmd.exe would open a console; conhost --headless gives it none.
	command := filepath.Join(system, "conhost.exe") + ` --headless ` + filepath.Join(system, "cmd.exe") + ` /d /c rd /s /q "` + directory + `"`
	if len(command) > 260 { // Windows ignores a longer RunOnce command
		return errors.New("the Windows uninstall helper directory path is too long to schedule its removal")
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, windowsUninstallDependenciesOf(ctx).runOnceKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, key.Close()) }()
	return key.SetStringValue(windowsUninstallRunOnceName(directory), command)
}

// asWindowsUninstallUser runs operation as the user without elevation (windowssecurity.WithUnelevatedToken).
// The helper directory is in the user's temporary files: the user, or anything that runs as the user, can plant
// a link in it at any moment, and no check can close that. So everything pb does there (its files, the helper
// copy, removing them) runs as the user, also in the elevated helper and in a pb uninstall that was started
// elevated: a planted link then reaches only what the user could reach anyway.
func asWindowsUninstallUser(operation func() error) error {
	return windowssecurity.WithUnelevatedToken(operation)
}

// writeWindowsUninstallStatus writes the status file for a process that may be elevated.
func writeWindowsUninstallStatus(path string, status windowsUninstallStatus) error {
	return asWindowsUninstallUser(func() error { return writeProtectedWindowsUninstallJSON(path, status) })
}

// writeProtectedWindowsUninstallJSON replaces a file of the helper directory. Callers run it as the user
// (asWindowsUninstallUser). atomicfile creates the temporary file under a random name with its final access
// list and never follows a link at the destination.
func writeProtectedWindowsUninstallJSON(path string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	sddl, err := uninstallWindowsSDDLDetailed()
	if err != nil {
		return err
	}
	return atomicfile.Write(path, encoded, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: sddl})
}

func installedWindowsParentPID() uint32 {
	processID := uint32(os.Getppid())
	if processID == 0 {
		return 0
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, processID)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(handle)
	buffer := make([]uint16, 32768)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil || size == 0 {
		return 0
	}
	path := windows.UTF16ToString(buffer[:size])
	layout, err := service.DefaultLayout("windows")
	if err != nil || !ownedpaths.Within(layout.InstallRoot, path) {
		return 0
	}
	return processID
}

func waitForWindowsProcess(ctx context.Context, processID uint32, deadline time.Time) (result error) {
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, processID)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() {
		if err := windows.CloseHandle(handle); err != nil {
			result = windowsUninstallLocalFailure("", result, err)
		}
	}()
	for {
		if time.Now().UTC().After(deadline) {
			return context.DeadlineExceeded
		}
		select {
		case <-ctx.Done():
			return windowsUninstallLocalFailure("", ctx.Err(), context.Cause(ctx))
		default:
		}
		result, err := windows.WaitForSingleObject(handle, 250)
		if err != nil {
			return err
		}
		if result == windows.WAIT_OBJECT_0 {
			return nil
		}
		if result != uint32(windows.WAIT_TIMEOUT) {
			return fmt.Errorf("wait for uninstall parent %d returned %d", processID, result)
		}
	}
}

// validWindowsUninstallLeftover accepts the leftover list only on a completed status and only as a few clean absolute paths.
func validWindowsUninstallLeftover(status windowsUninstallStatus) bool {
	if len(status.Leftover) == 0 {
		return true
	}
	if status.State != "completed" || len(status.Leftover) > 8 {
		return false
	}
	for _, path := range status.Leftover {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) > 520 {
			return false
		}
	}
	return true
}
