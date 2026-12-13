//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// covR3win02HelperRun is one runWindowsUninstallHelper fixture: a protected
// helper directory under a short temp root, a plan naming a dead parent pid,
// Administrators-owned user state in the owner's profile, and a credential
// directory redirected through LOCALAPPDATA (the real purge at
// uninstall_product_windows.go:604, config.PurgeCredentialStore, resolves
// <LOCALAPPDATA>\Paperboat\credentials and removes only owned entries
// there: the 64-hex-char *.dpapi names dpapiSecretPath creates, so the
// fixture credential file below uses exactly that shape). The user-state
// file is likewise named from the owned set the helper removes at a
// Paperboat root (ownedpaths app tree: config.json): removePathPreserving
// (uninstall_command.go) deletes only owned entries and removes the root
// itself only when nothing is left in it, so a name owned only deeper in
// the tree (state.db) would correctly be kept with its directory.
type covR3win02HelperRun struct {
	ctx           context.Context
	planPath      string
	statusPath    string
	userState     string
	userStateFile string
	credFile      string
	credKeepFile  string
	ownerSID      string
	purgeCalls    int
	purgeOwnerSID string
}

func covR3win02SetupHelperRun(t *testing.T, systemErr error) *covR3win02HelperRun {
	t.Helper()

	// A short temp root, not t.TempDir: the scheduled RunOnce removal command
	// (length-checked at :929) names this directory, and t.TempDir carries
	// this test's long name.
	base, err := os.MkdirTemp("", "pbwin02-")
	if err != nil {
		t.Fatalf("covr3win02: create helper temp root: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	rootDir := filepath.Join(base, "Paperboat Uninstall")
	directory := filepath.Join(rootDir, "0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatalf("covr3win02: create helper directory: %v", err)
	}
	if err := protectWindowsUninstallPath(rootDir, true); err != nil {
		t.Fatalf("covr3win02: protect helper root: %v", err)
	}
	if err := protectWindowsUninstallPath(directory, true); err != nil {
		t.Fatalf("covr3win02: protect helper directory: %v", err)
	}

	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil {
		t.Fatalf("covr3win02: current token user: %v", err)
	}
	if user == nil || user.User.Sid == nil {
		t.Fatal("covr3win02: current token user has no SID")
	}
	profile, err := windows.GetCurrentThreadEffectiveToken().GetUserProfileDirectory()
	if err != nil {
		t.Fatalf("covr3win02: current user profile: %v", err)
	}
	ownerSID := user.User.Sid.String()

	// User state below the real profile, owned by Administrators as an
	// elevated pb leaves it: the plan reader accepts it only through the
	// trusted-creator branch (Paperboat namespace in this exact profile,
	// owner Administrators), and the removal refuses anything outside it.
	scratch, err := os.MkdirTemp(profile, "paperboat-covr3win02-")
	if err != nil {
		t.Fatalf("covr3win02: create profile scratch: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(scratch) })
	userState := filepath.Join(scratch, "Paperboat")
	userStateFile := filepath.Join(userState, "config.json")
	if err := os.MkdirAll(userState, 0o700); err != nil {
		t.Fatalf("covr3win02: create user state: %v", err)
	}
	if err := os.WriteFile(userStateFile, []byte("covr3win02-user-state"), 0o600); err != nil {
		t.Fatalf("covr3win02: write user state file: %v", err)
	}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatalf("covr3win02: Administrators SID: %v", err)
	}
	if err := windows.SetNamedSecurityInfo(userState, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, administrators, nil, nil, nil); err != nil {
		t.Fatalf("covr3win02: set user state owner: %v", err)
	}
	// Grant the user (not just Administrators) so the as-user removal can
	// proceed; ownership above is what the plan and handle checks read.
	if err := protectWindowsUninstallPath(userState, true); err != nil {
		t.Fatalf("covr3win02: protect user state: %v", err)
	}
	if err := protectWindowsUninstallPath(userStateFile, false); err != nil {
		t.Fatalf("covr3win02: protect user state file: %v", err)
	}

	credBase := filepath.Join(base, "localappdata")
	credDir := filepath.Join(credBase, "Paperboat", "credentials")
	if err := os.MkdirAll(credDir, 0o700); err != nil {
		t.Fatalf("covr3win02: create credential directory: %v", err)
	}
	if err := protectWindowsUninstallPath(credDir, true); err != nil {
		t.Fatalf("covr3win02: protect credential directory: %v", err)
	}
	credFile := filepath.Join(credDir, strings.Repeat("0123456789abcdef", 4)+".dpapi")
	credKeepFile := filepath.Join(credDir, "keep.txt")
	if err := os.WriteFile(credFile, []byte("covr3win02-secret"), 0o600); err != nil {
		t.Fatalf("covr3win02: write credential file: %v", err)
	}
	if err := os.WriteFile(credKeepFile, []byte("covr3win02-keep"), 0o600); err != nil {
		t.Fatalf("covr3win02: write non-credential file: %v", err)
	}
	if err := protectWindowsUninstallPath(credFile, false); err != nil {
		t.Fatalf("covr3win02: protect credential file: %v", err)
	}
	t.Setenv("LOCALAPPDATA", credBase)

	runOnceKey := `Software\Paperboat Test\RunOnce covr3win02-` + strconv.Itoa(os.Getpid())
	t.Cleanup(func() { _ = registry.DeleteKey(registry.CURRENT_USER, runOnceKey) })

	planPath := filepath.Join(directory, "plan.json")
	statusPath := filepath.Join(directory, "status.json")
	now := time.Now().UTC()
	plan := windowsUninstallPlan{
		Schema:           windowsUninstallPlanSchema,
		SupportReference: supportref.New(),
		ProcessIDs:       []uint32{covR3win02ExitedChildPID(t)},
		StatusPath:       statusPath,
		OwnerSID:         ownerSID,
		OwnerProfile:     profile,
		UserStatePaths:   []string{userState},
		CreatedAt:        now,
		ExpiresAt:        now.Add(elevation.PurgeDuration),
	}
	if err := writeProtectedWindowsUninstallJSON(planPath, plan); err != nil {
		t.Fatalf("covr3win02: write plan: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	ctx = withWindowsUninstallDependencies(ctx, func(d *windowsUninstallDependencies) {
		d.executable = func() (string, error) {
			return filepath.Join(directory, "paperboat-uninstall-helper.exe"), nil
		}
		d.runOnceKey = runOnceKey
	})

	run := &covR3win02HelperRun{
		ctx:           ctx,
		planPath:      planPath,
		statusPath:    statusPath,
		userState:     userState,
		userStateFile: userStateFile,
		credFile:      credFile,
		credKeepFile:  credKeepFile,
		ownerSID:      ownerSID,
	}
	originalPurge := purgeWindowsHostRuntime
	purgeWindowsHostRuntime = func(_ context.Context, sid string) error {
		run.purgeCalls++
		run.purgeOwnerSID = sid
		return systemErr
	}
	t.Cleanup(func() { purgeWindowsHostRuntime = originalPurge })
	return run
}

func covR3win02RequireHelperFile(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("covr3win02: %s contents=%q err=%v, want %q kept", path, got, err, want)
	}
}

func covR3win02RequireHelperAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("covr3win02: %s err=%v, want absent", path, err)
	}
}

func covR3win02ReadHelperStatus(t *testing.T, path string) windowsUninstallStatus {
	t.Helper()
	status, err := readWindowsUninstallStatus(path)
	if err != nil {
		t.Fatalf("covr3win02: read status %s: %v", path, err)
	}
	return status
}

// The helper must not destroy the user's credentials or state when the system
// purge fails: it writes "failed", keeps both byte-identical, and keeps
// plan.json so a retry can run. Only a confirmed system purge may purge the
// credential store, remove user state, and drop plan.json.
func TestCovR3Win02WindowsUninstallHelperGatesCredentialPurgeOnSystemPurge(t *testing.T) {
	if !elevation.IsCurrentProcessElevated() {
		t.Skip("requires an elevated administrator: only then does the process hold rights its user lacks")
	}
	systemErr := errors.New("covr3win02 fake system purge failure")

	t.Run("system purge failure keeps credentials and user state", func(t *testing.T) {
		run := covR3win02SetupHelperRun(t, systemErr)
		err := runWindowsUninstallHelper(run.ctx, run.planPath)
		if !errors.Is(err, systemErr) {
			t.Fatalf("covr3win02: helper err=%v, want it to wrap the system purge failure %v", err, systemErr)
		}
		if run.purgeCalls != 1 || run.purgeOwnerSID != run.ownerSID {
			t.Fatalf("covr3win02: system purge calls=%d owner=%q, want 1 call for owner %q", run.purgeCalls, run.purgeOwnerSID, run.ownerSID)
		}
		if status := covR3win02ReadHelperStatus(t, run.statusPath); status.State != "failed" {
			t.Fatalf("covr3win02: status state=%q, want failed", status.State)
		}
		covR3win02RequireHelperFile(t, run.credFile, "covr3win02-secret")
		covR3win02RequireHelperFile(t, run.userStateFile, "covr3win02-user-state")
		if _, err := os.Lstat(run.planPath); err != nil {
			t.Fatalf("covr3win02: plan.json removed after a system purge failure: %v, want it kept for a retry", err)
		}
	})

	t.Run("system purge success purges credentials and user state", func(t *testing.T) {
		run := covR3win02SetupHelperRun(t, nil)
		if err := runWindowsUninstallHelper(run.ctx, run.planPath); err != nil {
			t.Fatalf("covr3win02: helper err=%v, want nil", err)
		}
		if run.purgeCalls != 1 || run.purgeOwnerSID != run.ownerSID {
			t.Fatalf("covr3win02: system purge calls=%d owner=%q, want 1 call for owner %q", run.purgeCalls, run.purgeOwnerSID, run.ownerSID)
		}
		if status := covR3win02ReadHelperStatus(t, run.statusPath); status.State != "completed" {
			t.Fatalf("covr3win02: status state=%q, want completed", status.State)
		}
		covR3win02RequireHelperAbsent(t, run.credFile)
		covR3win02RequireHelperFile(t, run.credKeepFile, "covr3win02-keep")
		covR3win02RequireHelperAbsent(t, run.userStateFile)
		covR3win02RequireHelperAbsent(t, run.userState)
		covR3win02RequireHelperAbsent(t, run.planPath)
	})

	// hostinstall.UninstallReportingRestart's sentinel: removed except files in use, which go at the restart. That is
	// a completed removal that says so, never a failure; joined with any failure it is a failure.
	t.Run("removal at restart completes and says so", func(t *testing.T) {
		run := covR3win02SetupHelperRun(t, hostinstall.ErrRemovalAtRestart)
		if err := runWindowsUninstallHelper(run.ctx, run.planPath); err != nil {
			t.Fatalf("covr3win02: helper err=%v, want nil", err)
		}
		status := covR3win02ReadHelperStatus(t, run.statusPath)
		if status.State != "completed" || !status.RemovalAtRestart {
			t.Fatalf("covr3win02: status state=%q removal_at_restart=%v, want completed and true", status.State, status.RemovalAtRestart)
		}
		covR3win02RequireHelperAbsent(t, run.credFile)
		covR3win02RequireHelperAbsent(t, run.userStateFile)
	})
	t.Run("removal at restart joined with a failure fails", func(t *testing.T) {
		run := covR3win02SetupHelperRun(t, errors.Join(hostinstall.ErrRemovalAtRestart, systemErr))
		if err := runWindowsUninstallHelper(run.ctx, run.planPath); !errors.Is(err, systemErr) {
			t.Fatalf("covr3win02: helper err=%v, want the failure", err)
		}
		if status := covR3win02ReadHelperStatus(t, run.statusPath); status.State != "failed" || status.RemovalAtRestart {
			t.Fatalf("covr3win02: status state=%q removal_at_restart=%v, want failed and false", status.State, status.RemovalAtRestart)
		}
		covR3win02RequireHelperFile(t, run.credFile, "covr3win02-secret")
	})
}
