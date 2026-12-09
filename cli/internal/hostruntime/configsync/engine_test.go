package configsync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

type recordingSyncer struct {
	mu      sync.Mutex
	calls   int
	results chan struct{}
}

type failingSyncer struct{ err error }

func (s failingSyncer) Sync(context.Context, string) (PublishResult, error) {
	return PublishResult{}, s.err
}

type retryingSyncer struct {
	mu       sync.Mutex
	failures int
	calls    int
	err      error
}

func (s *retryingSyncer) Sync(context.Context, string) (PublishResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.calls <= s.failures {
		return PublishResult{}, s.err
	}
	return PublishResult{RemoteRevision: "head", Landed: true}, nil
}

func (s *recordingSyncer) Sync(context.Context, string) (PublishResult, error) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	select {
	case s.results <- struct{}{}:
	default:
	}
	return PublishResult{RemoteRevision: "head", Landed: true}, nil
}

func TestEngineRunsInitialSyncAndBoundedShutdownFlush(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	descriptor := RuntimeDescriptor{
		WriteMode: "leased_writes", Mode: ModeBidirectional,
		RepositoryID: "repository", AssignmentID: "assignment", AssignmentVersion: 1, EnvironmentID: "environment",
		MachineID: "helper", WarningRevision: "warning",
		InstallationGeneration: 1,
		Policy: RuntimePolicy{
			Format: "paperboat-config-plaintext-v1", Revision: "policy",
			ManifestContract: ManifestContractVersion, ManifestMaxBytes: DefaultManifestMaxBytes,
			ManifestMaxLines: DefaultManifestMaxLines, ManifestMaxPatternBytes: DefaultManifestMaxPatternBytes,
			MaxFileBytes: 1 << 20, MaxBatchBytes: 2 << 20, Debounce: time.Second,
			MinimumPushInterval: time.Minute, MaximumDirtyDelay: time.Minute,
			RemotePollInterval: time.Hour, RetryLimit: 1, ShutdownFlushTimeout: time.Second, SummaryLimit: 10,
		},
	}
	syncer := &recordingSyncer{results: make(chan struct{}, 4)}
	wake := make(chan struct{}, 1)
	engine, err := NewEngine(EngineConfig{
		HomeRoot: home, Descriptor: descriptor, Syncer: syncer,
		StatusPath: filepath.Join(state, "status.json"), Wake: wake,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := engine.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-syncer.results:
	case <-time.After(time.Second):
		t.Fatal("initial sync did not run")
	}
	// Another machine published: the server's config topic wakes a pass long before the hourly poll.
	wake <- struct{}{}
	select {
	case <-syncer.results:
	case <-time.After(time.Second):
		t.Fatal("wake did not start a sync")
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer shutdownCancel()
	if err := engine.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-syncer.results:
	case <-time.After(time.Second):
		t.Fatal("shutdown flush did not run")
	}
}

func TestEngineRestoresAndAdvancesSyncRevision(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	descriptor := RuntimeDescriptor{
		WriteMode: "leased_writes", Mode: ModeBidirectional, RepositoryID: "repository", AssignmentID: "assignment", AssignmentVersion: 1,
		EnvironmentID: "environment", MachineID: "helper", WarningRevision: "warning",
		InstallationGeneration: 1,
		Policy: RuntimePolicy{
			Format: "paperboat-config-plaintext-v1", Revision: "policy",
			ManifestContract: ManifestContractVersion, ManifestMaxBytes: DefaultManifestMaxBytes,
			ManifestMaxLines: DefaultManifestMaxLines, ManifestMaxPatternBytes: DefaultManifestMaxPatternBytes,
			MaxFileBytes: 1 << 20, MaxBatchBytes: 2 << 20, Debounce: time.Second,
			MinimumPushInterval: time.Minute, MaximumDirtyDelay: time.Minute,
			RemotePollInterval: time.Hour, RetryLimit: 1, ShutdownFlushTimeout: time.Second, SummaryLimit: 10,
		},
	}
	statusPath := filepath.Join(state, "status.json")
	if err := WriteStatus(statusPath, Status{
		State: "healthy", Mode: descriptor.Mode, RepositoryID: descriptor.RepositoryID, AssignmentID: descriptor.AssignmentID,
		EnvironmentID: descriptor.EnvironmentID, MachineID: descriptor.MachineID,
		InstallationGeneration: descriptor.InstallationGeneration, WarningRevision: descriptor.WarningRevision,
		PolicyRevision: descriptor.Policy.Revision, SyncRevision: 7, UpdatedAt: now,
	}, descriptor.Policy.SummaryLimit); err != nil {
		t.Fatal(err)
	}
	syncer := &recordingSyncer{results: make(chan struct{}, 1)}
	engine, err := NewEngine(EngineConfig{
		HomeRoot: home, Descriptor: descriptor, Syncer: syncer, StatusPath: statusPath,
		Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if engine.status.SyncRevision != 7 {
		t.Fatalf("restored status = %#v, want last proven revision", engine.status)
	}
	if err := engine.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, err := ReadStatus(statusPath, descriptor.Policy.SummaryLimit)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != "healthy" || status.SyncRevision != 8 {
		t.Fatalf("acknowledged status = %#v", status)
	}
}

func TestEngineRecordsFailedSyncRevisionWithoutSuccess(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	descriptor := RuntimeDescriptor{
		WriteMode: "leased_writes", Mode: ModeBidirectional, RepositoryID: "repository", AssignmentID: "assignment", AssignmentVersion: 1,
		EnvironmentID: "environment", MachineID: "helper", WarningRevision: "warning",
		InstallationGeneration: 1,
		Policy: RuntimePolicy{
			Format: "paperboat-config-plaintext-v1", Revision: "policy",
			ManifestContract: ManifestContractVersion, ManifestMaxBytes: DefaultManifestMaxBytes,
			ManifestMaxLines: DefaultManifestMaxLines, ManifestMaxPatternBytes: DefaultManifestMaxPatternBytes,
			MaxFileBytes: 1 << 20, MaxBatchBytes: 2 << 20, Debounce: time.Second,
			MinimumPushInterval: time.Minute, MaximumDirtyDelay: time.Minute,
			RemotePollInterval: time.Hour, RetryLimit: 1, ShutdownFlushTimeout: time.Second, SummaryLimit: 10,
		},
	}
	engine, err := NewEngine(EngineConfig{
		HomeRoot: home, Descriptor: descriptor, Syncer: failingSyncer{err: ErrRemoteRevisionChanged},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Apply(context.Background()); !errors.Is(err, ErrRemoteRevisionChanged) {
		t.Fatalf("error = %v", err)
	}
	if engine.status.SyncRevision != 1 || engine.status.State != "pending" || engine.status.ErrorCode != "remote_revision_changed" || engine.status.LastSuccessfulAt != nil {
		t.Fatalf("failed sync status = %#v", engine.status)
	}
}

func TestEngineRetriesSafeFailuresAndReportsLeaseContention(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	descriptor := RuntimeDescriptor{
		WriteMode: "leased_writes", Mode: ModeBidirectional, RepositoryID: "repository", AssignmentID: "assignment", AssignmentVersion: 1,
		EnvironmentID: "environment", MachineID: "helper", WarningRevision: "warning", InstallationGeneration: 1,
		Policy: RuntimePolicy{
			Format: "paperboat-config-plaintext-v1", Revision: "policy", ManifestContract: ManifestContractVersion,
			ManifestMaxBytes: DefaultManifestMaxBytes, ManifestMaxLines: DefaultManifestMaxLines, ManifestMaxPatternBytes: DefaultManifestMaxPatternBytes,
			MaxFileBytes: 1 << 20, MaxBatchBytes: 2 << 20, Debounce: time.Second, MinimumPushInterval: time.Minute,
			MaximumDirtyDelay: time.Minute, RemotePollInterval: time.Hour, RetryLimit: 3, ShutdownFlushTimeout: time.Second, SummaryLimit: 10,
		},
	}
	syncer := &retryingSyncer{failures: 2, err: ErrLeaseBusy}
	engine, err := NewEngine(EngineConfig{HomeRoot: home, Descriptor: descriptor, Syncer: syncer})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if syncer.calls != 3 || engine.status.State != "healthy" {
		t.Fatalf("calls = %d, status = %#v", syncer.calls, engine.status)
	}

	engine, err = NewEngine(EngineConfig{HomeRoot: home, Descriptor: descriptor, Syncer: failingSyncer{err: ErrLeaseBusy}})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Apply(context.Background()); !errors.Is(err, ErrLeaseBusy) {
		t.Fatalf("error = %v", err)
	}
	if engine.status.State != "pending" || engine.status.ErrorCode != "lease_busy" ||
		len(engine.status.RecoveryActions) != 1 || engine.status.RecoveryActions[0] != "wait_for_lease" {
		t.Fatalf("lease contention status = %#v", engine.status)
	}
}

func TestEngineDoesNotRetryUncertainPublication(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	descriptor := testEngineDescriptor(3)
	syncer := &retryingSyncer{failures: 3, err: ErrSyncUncertain}
	engine, err := NewEngine(EngineConfig{HomeRoot: home, Descriptor: descriptor, Syncer: syncer})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Apply(context.Background()); !errors.Is(err, ErrSyncUncertain) {
		t.Fatalf("error = %v", err)
	}
	if syncer.calls != 1 || engine.status.State != "sync_uncertain" {
		t.Fatalf("calls = %d, status = %#v", syncer.calls, engine.status)
	}
}

func testEngineDescriptor(retryLimit int) RuntimeDescriptor {
	return RuntimeDescriptor{
		WriteMode: "leased_writes", Mode: ModeBidirectional, RepositoryID: "repository", AssignmentID: "assignment", AssignmentVersion: 1,
		EnvironmentID: "environment", MachineID: "helper", WarningRevision: "warning", InstallationGeneration: 1,
		Policy: RuntimePolicy{
			Format: "paperboat-config-plaintext-v1", Revision: "policy", ManifestContract: ManifestContractVersion,
			ManifestMaxBytes: DefaultManifestMaxBytes, ManifestMaxLines: DefaultManifestMaxLines, ManifestMaxPatternBytes: DefaultManifestMaxPatternBytes,
			MaxFileBytes: 1 << 20, MaxBatchBytes: 2 << 20, Debounce: time.Second, MinimumPushInterval: time.Minute,
			MaximumDirtyDelay: time.Minute, RemotePollInterval: time.Hour, RetryLimit: retryLimit, ShutdownFlushTimeout: time.Second, SummaryLimit: 10,
		},
	}
}

func TestEngineRepositoryRecoveryErrorsKeepConsentIntact(t *testing.T) {
	for _, tc := range []struct {
		err                 error
		state, code, action string
		calls               int
	}{{ErrRepositoryCredentials, "error", "repository_credentials_required", "configure_repository_credentials", 1}, {ErrRepositoryUnavailable, "offline", "repository_unavailable", "check_repository_access", 2}, {&PathRuleError{Code: "unsafe_destination"}, "error", "config_path_invalid", "fix_path_rules", 1}} {
		t.Run(tc.code, func(t *testing.T) {
			home := resolvedTempDir(t)
			syncer := &retryingSyncer{failures: 3, err: tc.err}
			engine, err := NewEngine(EngineConfig{HomeRoot: home, Descriptor: testEngineDescriptor(2), Syncer: syncer})
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Apply(context.Background()); !errors.Is(err, tc.err) {
				t.Fatalf("error: %v", err)
			}
			if engine.status.State != tc.state || engine.status.ErrorCode != tc.code || len(engine.status.RecoveryActions) == 0 || engine.status.RecoveryActions[0] != tc.action || syncer.calls != tc.calls {
				t.Fatalf("status %#v calls %d", engine.status, syncer.calls)
			}
		})
	}
}

func TestEngineMixedRepositoryFailureStaysOperationalAndRecovers(t *testing.T) {
	operational := repositoryUnavailableFailure(fmt.Errorf("private cache /home/user/.config/paperboat: %w", syscall.EIO))
	mixed := errors.Join(repositoryCredentialsFailure(os.ErrNotExist), operational)
	syncer := &retryingSyncer{failures: 1, err: mixed}
	engine, err := NewEngine(EngineConfig{HomeRoot: resolvedTempDir(t), Descriptor: testEngineDescriptor(1), Syncer: syncer})
	if err != nil {
		t.Fatal(err)
	}

	err = engine.Apply(context.Background())
	if !errors.Is(err, ErrRepositoryCredentials) || !errors.Is(err, ErrRepositoryUnavailable) || !errors.Is(err, os.ErrNotExist) || !errors.Is(err, syscall.EIO) || strings.Contains(err.Error(), "/home/user") {
		t.Fatalf("mixed failure lost a cause/classification or exposed a path: %v", err)
	}
	if engine.status.State != "offline" || engine.status.ErrorCode != "repository_unavailable" || !retryableSyncError(err) {
		t.Fatalf("mixed operational failure was treated as a credential rejection: status=%#v retryable=%t", engine.status, retryableSyncError(err))
	}
	if err := engine.Apply(context.Background()); err != nil {
		t.Fatalf("repository did not recover on the next cycle: %v", err)
	}
	if engine.status.State != "healthy" || syncer.calls != 2 {
		t.Fatalf("repository recovery state=%q calls=%d", engine.status.State, syncer.calls)
	}
}

func TestEngineCleanupFailureDoesNotBecomeConfigurationValidation(t *testing.T) {
	for _, tc := range []struct {
		name, state, code, action string
		primary                   error
	}{
		{name: "validation", state: "offline", code: "repository_unavailable", action: "check_repository_access", primary: fmt.Errorf("invalid config: %w", ErrSourceConfigInvalid)},
		{name: "publication_uncertain", state: "sync_uncertain", code: "sync_uncertain", action: "observe_remote", primary: ErrSyncUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cleanup := repositoryUnavailableFailure(fmt.Errorf("private staging cleanup: %w", syscall.EIO))
			mixed := repositoryCleanupFailure(tc.primary, cleanup)
			engine, err := NewEngine(EngineConfig{HomeRoot: resolvedTempDir(t), Descriptor: testEngineDescriptor(1), Syncer: failingSyncer{err: mixed}})
			if err != nil {
				t.Fatal(err)
			}

			err = engine.Apply(context.Background())
			if !errors.Is(err, ErrRepositoryUnavailable) || !errors.Is(err, syscall.EIO) || !errors.Is(err, tc.primary) {
				t.Fatalf("combined failure lost its original state or cleanup causes: %v", err)
			}
			if engine.status.State != tc.state || engine.status.ErrorCode != tc.code || len(engine.status.RecoveryActions) == 0 || engine.status.RecoveryActions[0] != tc.action {
				t.Fatalf("cleanup failure changed the wrong owner state: %#v", engine.status)
			}
		})
	}
}

func TestEnginePreservesSyncAndWatchResetFailuresTogether(t *testing.T) {
	home := resolvedTempDir(t)
	syncFailure := errors.New("sync unavailable")
	engine, err := NewEngine(EngineConfig{
		HomeRoot: home, Descriptor: testEngineDescriptor(1), Syncer: failingSyncer{err: syncFailure},
	})
	if err != nil {
		t.Fatal(err)
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	engine.watcher = watcher
	engine.mapping.rules = []PathRule{{
		ID: "invalid-watch", RepositoryPath: ".", LocalPath: "relative-watch-root", Kind: "directory",
	}}

	got := engine.syncNow(context.Background())
	if !errors.Is(got, syncFailure) || !errors.Is(got, ErrPathRuleInvalid) {
		t.Fatalf("combined sync/watch failure lost a cause: %v", got)
	}
}

// A write after a quiet period publishes after the debounce, not after the push floor of the last push.
func TestEngineNextDelayPublishesQuietWriteAfterDebounce(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	engine := &Engine{clock: func() time.Time { return now }}
	engine.descriptor.Policy = RuntimePolicy{Debounce: 2 * time.Second, MinimumPushInterval: 10 * time.Second, MaximumDirtyDelay: time.Minute}
	engine.lastPush = now.Add(-30 * time.Second)
	if got := engine.nextDelay(); got != 2*time.Second {
		t.Fatalf("quiet write delay = %v, want 2s", got)
	}
	engine.lastPush = now.Add(-3 * time.Second)
	if got := engine.nextDelay(); got != 7*time.Second {
		t.Fatalf("write right after a push delay = %v, want 7s", got)
	}
}

type publishedDiagnostics struct{ revision string }

func (d *publishedDiagnostics) Diagnostics() ReconciliationDiagnostics {
	return ReconciliationDiagnostics{LastPublishedRevision: d.revision}
}

// A clean pass (the 60 s remote poll) lands without a commit and must not start the push floor; a new commit does.
func TestEngineCleanPassDoesNotStartPushFloor(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := &publishedDiagnostics{}
	engine, err := NewEngine(EngineConfig{HomeRoot: home, Descriptor: testEngineDescriptor(1), Syncer: &recordingSyncer{results: make(chan struct{}, 4)}, Diagnostics: diagnostics})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Apply(context.Background()); err != nil || !engine.lastPush.IsZero() {
		t.Fatalf("clean pass: err=%v lastPush=%v", err, engine.lastPush)
	}
	diagnostics.revision = "commit-1"
	if err := engine.Apply(context.Background()); err != nil || engine.lastPush.IsZero() {
		t.Fatalf("publishing pass: err=%v lastPush=%v", err, engine.lastPush)
	}
	pushed := engine.lastPush
	if err := engine.Apply(context.Background()); err != nil || !engine.lastPush.Equal(pushed) {
		t.Fatalf("clean pass after a publish moved lastPush %v -> %v (err %v)", pushed, engine.lastPush, err)
	}
}

// P-09: a repository the server says is gone is final (no in-pass retries, says what to do) and holds the engine's
// timed passes instead of polling it at RemotePollInterval; a later success clears the hold.
func TestEngineUnreachableRepositoryIsFinalAndHoldsTimedPasses(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	syncer := &retryingSyncer{failures: 2, err: controlFailure(ErrRepositoryUnreachable, ErrRepositoryUnreachable)}
	engine, err := NewEngine(EngineConfig{HomeRoot: resolvedTempDir(t), Descriptor: testEngineDescriptor(3), Syncer: syncer, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Apply(context.Background()); !errors.Is(err, ErrRepositoryUnreachable) {
		t.Fatalf("error = %v", err)
	}
	if syncer.calls != 1 || engine.status.State != "error" || engine.status.ErrorCode != "repository_unreachable" ||
		len(engine.status.RecoveryActions) != 2 || engine.status.RecoveryActions[0] != "reconnect_github" || engine.status.RecoveryActions[1] != "choose_repository" {
		t.Fatalf("calls = %d, status = %#v", syncer.calls, engine.status)
	}
	if !engine.holdingUnreachable() {
		t.Fatal("timed passes are not held after an unreachable repository")
	}
	now = now.Add(unreachableHoldInitial + time.Second)
	if engine.holdingUnreachable() {
		t.Fatal("the hold did not end after its first interval")
	}
	if err := engine.Apply(context.Background()); !errors.Is(err, ErrRepositoryUnreachable) {
		t.Fatalf("second error = %v", err)
	}
	now = now.Add(unreachableHoldInitial + time.Second)
	if !engine.holdingUnreachable() {
		t.Fatal("the hold did not double while the repository stays unreachable")
	}
	if err := engine.Apply(context.Background()); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	if engine.holdingUnreachable() || engine.status.State != "healthy" {
		t.Fatalf("recovered engine still held: state %q", engine.status.State)
	}
}
