//go:build darwin || linux

package updated

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/freeze"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updateflow"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workerupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
)

var ErrActivationPending = errors.New("verified update activation is owned by the persistent recovery helper")
var ErrParticipantReadiness = errors.New("updated installation readiness unavailable")

type UnixParticipantProbe struct {
	Version                     string   `json:"version"`
	UpdaterVersion              string   `json:"updater_version"`
	State                       string   `json:"state"`
	Machines                    uint32   `json:"machines"`
	Running                     bool     `json:"running"`
	Enabled                     bool     `json:"enabled"`
	ControlPlaneUnavailableOnly bool     `json:"control_plane_unavailable_only"`
	Health                      []string `json:"health,omitempty"` // the daemon's health item codes
}

type UnixParticipants interface {
	Probe(context.Context) (UnixParticipantProbe, error)
	Restart(context.Context) error
	// OpenConnections counts the SSH streams and access forwards the enrolled daemon carries. An
	// update replaces the daemon and ends them.
	OpenConnections(context.Context) (liveconnections.Counts, error)
}

// UnixParticipantDrainer is a UnixParticipants that can hand the routing daemon over before the machine guard
// restarts: the old daemon stops gracefully (its open local forwards finish, bounded; it exits 0 with nothing to
// report) while its unlocked vaults are held, instead of being left on a guard that restarts under it (canaries
// 2026-12-07: broken_pipe, then exit 1). Drain returns nil, nil when there is nothing to hand over or this platform
// cannot (only a root updater on systemd can keep the unit stopped).
type UnixParticipantDrainer interface {
	Drain(context.Context) (UnixDaemonHandover, error)
}

// UnixDaemonHandover is a drained daemon waiting to start. Start starts it (on whatever binary is installed by
// then) and gives it the held vaults; it is safe to call more than once and must be called on every path.
type UnixDaemonHandover interface {
	Start(context.Context) error
}

// UnixActivationController operates fixed native jobs, never a release-selected
// command. Install registers the verified previous executable as a durable job.
type UnixActivationController interface {
	Install(context.Context, string, map[string]string) error
	Retire(context.Context) error
}

type unixActivationHandoff struct {
	Schema                  string               `json:"schema"`
	PriorOwnerRecorded      bool                 `json:"prior_owner_recorded"`
	OwnerProvenanceRecorded bool                 `json:"owner_provenance_recorded"`
	Previous                workerupdate.Release `json:"previous"`
	Candidate               string               `json:"candidate"`
	ApprovalID              string               `json:"approval_id"`
	Manual                  bool                 `json:"manual"`
	Force                   bool                 `json:"force,omitempty"`
	Started                 bool                 `json:"started"`
	Baseline                UnixParticipantProbe `json:"baseline"`
	RequireInventory        bool                 `json:"require_inventory"`
	RecoveryTimeout         time.Duration        `json:"recovery_timeout"`
	ParticipantsTouched     bool                 `json:"participants_touched"`
	ActiveTerminalBusy      bool                 `json:"active_terminal_busy,omitempty"`
	BusyRequiredVersion     string               `json:"busy_required_version,omitempty"`
	BusyNextCheckAt         time.Time            `json:"busy_next_check_at,omitempty,omitzero"`
	// Failures counts helper runs that ended in an error; NextAttemptAt is when the next may start (backoff).
	Failures      int       `json:"failures,omitempty"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitempty,omitzero"`
}

const unixHandoffSchema = "paperboat.update-activation/v1"

func unixHandoffPath(root string) string { return filepath.Join(root, "activation", "handoff.json") }

func readUnixHandoff(root string) (*unixActivationHandoff, error) {
	if err := secureRoot(root); err != nil {
		return nil, err
	}
	path := unixHandoffPath(root)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err = secureRoot(filepath.Dir(path)); err != nil {
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 64<<10 {
		return nil, ErrInvalidConfig
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var value unixActivationHandoff
	decoder := json.NewDecoder(io.LimitReader(file, 64<<10))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&value) != nil || decoder.Decode(&extra) != io.EOF || value.Schema != unixHandoffSchema || !approvalIDPattern.MatchString(value.ApprovalID) || value.Previous.Version == "" || value.Previous.Length <= 0 || len(value.Previous.SHA256) != 64 || value.Candidate == "" || value.ActiveTerminalBusy != (value.BusyRequiredVersion != "" && !value.BusyNextCheckAt.IsZero()) {
		return nil, ErrInvalidConfig
	}
	return &value, nil
}

// UnixActivationCandidate is the version a queued or running signed activation installs, or "" without one.
func UnixActivationCandidate(root string) string {
	handoff, err := readUnixHandoff(root)
	if err != nil || handoff == nil {
		return ""
	}
	return handoff.Candidate
}

// UnixActivationActive lets a restarted ordinary updater initialize without
// refreshing shared TUF state while the recovery helper owns the transaction.
func UnixActivationActive(root, binary string, loadInstalled func() (installsource.Source, error)) (workerupdate.Release, bool, error) {
	handoff, err := readUnixHandoff(root)
	if err != nil || handoff == nil {
		return workerupdate.Release{}, false, err
	}
	active, err := unixHandoffActive(root, handoff, binary, loadInstalled)
	return active, true, err
}

func unixHandoffActive(root string, handoff *unixActivationHandoff, binary string, loadInstalled func() (installsource.Source, error)) (workerupdate.Release, error) {
	journal, err := updateflow.Load(filepath.Join(root, "transaction.json"))
	if errors.Is(err, os.ErrNotExist) {
		return handoff.Previous, nil
	}
	if err != nil {
		return workerupdate.Release{}, err
	}
	if journal.Stage == updateflow.StageIdle {
		if loadInstalled != nil {
			source, err := loadInstalled()
			if err != nil {
				return workerupdate.Release{}, err
			}
			return workerupdate.InstalledBaseline(source, binary)
		}
		return workerupdate.ActiveReleaseFromJournal(filepath.Join(root, "transaction.json"), journal.ActiveVersion)
	}
	return handoff.Previous, nil
}

func writeUnixHandoff(root string, h *unixActivationHandoff) error {
	if _, err := secureChild(root, "activation"); err != nil {
		return err
	}
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return atomicfile.Write(unixHandoffPath(root), data, atomicfile.Options{Mode: 0600, OwnerUID: 0, OwnerGID: 0})
}

// The process lock is separate from the handoff marker: the marker survives a
// reboot; flock excludes simultaneous manager recovery and TUF cache writers.
func unixActivationLock(root string) (*os.File, error) {
	if err := secureRoot(root); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(filepath.Join(root, "activation.lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "activation.lock")
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		file.Close()
		return nil, ErrInvalidConfig
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrActivationPending
		}
		return nil, err
	}
	return file, nil
}

func verifiedUnixHelper(binary, path string, release workerupdate.Release) error {
	info, err := os.Lstat(binary)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() != release.Length {
		return workerupdate.ErrInvalidRelease
	}
	input, err := os.Open(binary)
	if err != nil {
		return err
	}
	defer input.Close()
	//paperboat:allow-source-policy atomic-replacement owner=updated reason=verified-protected-recovery-helper
	temporary, err := os.CreateTemp(filepath.Dir(path), ".helper-")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	defer temporary.Close()
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(temporary, digest), io.LimitReader(input, release.Length+1))
	if err != nil {
		return err
	}
	if n != release.Length || hex.EncodeToString(digest.Sum(nil)) != release.SHA256 {
		return workerupdate.ErrInvalidRelease
	}
	if err = temporary.Chmod(0700); err != nil {
		return err
	}
	if err = temporary.Sync(); err != nil {
		return err
	}
	if err = temporary.Close(); err != nil {
		return err
	}
	//paperboat:allow-source-policy atomic-replacement owner=updated reason=verified-protected-recovery-helper
	if err = os.Rename(temporary.Name(), path); err != nil {
		return err
	}
	return syncUnixDirectory(filepath.Dir(path))
}

func syncUnixDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func (s *Service) queueActivation(ctx context.Context, approvalID string) (workerupdate.Result, error) {
	return s.queueActivationWithApproval(ctx, approvalID, true, false)
}

// authorizeUnixHandoffForce runs under the activation flock. Once the helper
// starts, its in-memory intent is immutable; retry cannot claim a new force grant.
func authorizeUnixHandoffForce(root string, handoff *unixActivationHandoff, approvalID string, force bool) error {
	if handoff.ApprovalID != approvalID {
		return ErrCandidateChanged
	}
	if !force || handoff.Force {
		return nil
	}
	if handoff.Started || handoff.ParticipantsTouched {
		return ErrActivationPending
	}
	handoff.Force, handoff.Manual = true, true
	return writeUnixHandoff(root, handoff)
}

func (s *Service) queueActivationWithApproval(ctx context.Context, approvalID string, manual, force bool) (workerupdate.Result, error) {
	if err := s.requireCommittedSource(); err != nil {
		return workerupdate.Result{}, err
	}
	force = manual && force
	if !approvalIDPattern.MatchString(approvalID) {
		return workerupdate.Result{}, ErrApprovalRequired
	}
	result := workerupdate.Result{Version: s.currentManager().ActiveVersion()}
	lock, err := unixActivationLock(s.config.StateRoot)
	if errors.Is(err, ErrActivationPending) {
		if force {
			return result, ErrActivationPending
		}
		return result, nil
	}
	if err != nil {
		return result, err
	}
	defer lock.Close()
	if pending, err := nativeInstallPending(s.config.StateRoot); err != nil || pending {
		return result, errors.Join(ErrActivationPending, err)
	}
	handoff, err := readUnixHandoff(s.config.StateRoot)
	if err != nil {
		return result, err
	}
	if handoff != nil {
		if err := authorizeUnixHandoffForce(s.config.StateRoot, handoff, approvalID, force); err != nil {
			return result, err
		}
		result.Version = handoff.Candidate
		if handoff.ActiveTerminalBusy {
			return result, &autoupdate.ActiveTerminalSessionsError{RequiredVersion: handoff.BusyRequiredVersion}
		}
		return result, s.config.ActivationController.Install(ctx, filepath.Join(s.config.StateRoot, "activation", "pb"), s.config.Environment)
	}
	if err = s.refreshManager(); err != nil {
		return result, err
	}
	manager := s.currentManager()
	result.Version = manager.ActiveVersion()
	resolve := s.source.ResolveManual
	if !manual {
		resolve = s.source.Resolve
	}
	release, found, err := resolve(ctx)
	if err != nil || !found {
		return result, err
	}
	prepared, err := manager.PreparedCandidate()
	if err != nil {
		return result, err
	}
	current, err := workerupdate.PreparedCandidateForRelease(release)
	if err != nil {
		return result, err
	}
	if prepared.ID == "" {
		return result, ErrApprovalRequired
	}
	if prepared.ID != approvalID || current.ID != prepared.ID {
		return result, ErrCandidateChanged
	}
	owner, err := hostdproto.NewClient(s.config.SocketPath, s.config.Token, 35*time.Second, "")
	if err != nil {
		return result, err
	}
	if err := planOwnerMaintenance(ctx, s.config.StateRoot, owner, release, force); err != nil {
		return result, err
	}
	state, err := manager.TransactionState()
	if err != nil {
		return result, err
	}
	if err := unixReleaseQuarantined(state, release.Version, manual); err != nil {
		return result, err
	}
	if s.config.Active.LocalSource != nil {
		if err = s.config.Active.LocalSource.Verify(s.config.Binary); err != nil {
			return result, err
		}
	}
	baselineCtx, cancelBaseline := context.WithTimeout(ctx, 3*participantProbeTimeout)
	baseline, err := retryProbeParticipants(baselineCtx, s.config.Participants)
	cancelBaseline()
	if err != nil {
		return result, errors.Join(ErrParticipantReadiness, err)
	}
	if err = unixParticipantReady(baseline, s.config.Active.Version, baseline, baseline.Machines > 0 || baseline.State == "ready"); err != nil {
		return result, err
	}
	if err = s.refuseWhileConnectionsAreOpen(ctx, release.Version, force); err != nil {
		return result, err
	}
	if err = manager.Approve(ctx, approvalID); err != nil {
		return result, err
	}
	priorOwnerRecorded := false
	if s.config.PriorOwnerRecorded != nil {
		priorOwnerRecorded, err = s.config.PriorOwnerRecorded(ctx, s.config.Active)
		if err != nil {
			return result, err
		}
	}
	handoff = &unixActivationHandoff{Schema: unixHandoffSchema, PriorOwnerRecorded: priorOwnerRecorded, OwnerProvenanceRecorded: s.config.PriorOwnerRecorded != nil, ApprovalID: approvalID, Previous: s.config.Active, Candidate: release.Version, Manual: manual, Force: force, RecoveryTimeout: release.RollbackTimeout, Baseline: baseline, RequireInventory: baseline.Machines > 0 || baseline.State == "ready"}
	if _, err = secureChild(s.config.StateRoot, "activation"); err != nil {
		return result, err
	}
	helper := filepath.Join(s.config.StateRoot, "activation", "pb")
	if err = verifiedUnixHelper(s.config.Binary, helper, handoff.Previous); err != nil {
		return result, fmt.Errorf("prepare verified recovery executable: %w", err)
	}
	if err = writeUnixHandoff(s.config.StateRoot, handoff); err != nil {
		return result, err
	}
	result.Version = release.Version
	return result, s.config.ActivationController.Install(ctx, helper, s.config.Environment)
}

func (s *Service) refreshManager() error {
	var active workerupdate.Release
	var err error
	if s.config.LoadInstalledSource != nil {
		var pending bool
		active, pending, err = UnixActivationActive(s.config.StateRoot, s.config.Binary, s.config.LoadInstalledSource)
		if err == nil && !pending {
			var source installsource.Source
			source, err = s.config.LoadInstalledSource()
			if err == nil {
				active, err = workerupdate.InstalledBaseline(source, s.config.Binary)
			}
		}
	} else {
		active, err = workerupdate.ActiveReleaseFromJournal(filepath.Join(s.config.StateRoot, "transaction.json"), buildinfo.Version)
		if errors.Is(err, os.ErrNotExist) {
			active, err = s.config.Active, nil
		}
	}
	if err != nil {
		return err
	}
	manager, err := s.newManager(active)
	if err != nil {
		return err
	}
	s.managerMu.Lock()
	s.manager = manager
	// Under managerMu: the settings handler reads the active digest without controlMu (activeDigest).
	s.config.Active = active
	s.managerMu.Unlock()
	return nil
}

// activeDigest is the active release digest for callers that do not hold controlMu.
func (s *Service) activeDigest() string {
	s.managerMu.RLock()
	defer s.managerMu.RUnlock()
	return s.config.Active.SHA256
}

func (s *Service) currentManager() *workerupdate.Manager {
	s.managerMu.RLock()
	defer s.managerMu.RUnlock()
	return s.manager
}

// errCommitPending marks a helper attempt that ended with the native commit done but its finish
// (hostd ledger commit, manual refresh) failing; the journal schedules the retry.
var errCommitPending = errors.New("the update is installed but its finish is being retried")

// RunActivationHelper is the only process permitted to mutate a handed-off worker transaction. Its
// executable is the policy-authorized previous release. A failing finish after the native commit is
// retried here, each attempt honouring the journal's backoff and holding the activation lock only
// while it runs, so an uninstall can take it between attempts; the cap ends it in the journal.
func (s *Service) RunActivationHelper(ctx context.Context) error {
	for {
		if err := s.waitForNextAttempt(ctx); err != nil {
			return err
		}
		err := s.runActivationHelperOnce(ctx)
		if err != nil && !errors.Is(err, errCommitPending) && !errors.Is(err, ErrActivationPending) && ctx.Err() == nil {
			if ended, endErr := s.noteActivationFailure(ctx, s.currentManager()); endErr != nil {
				return errors.Join(err, endErr)
			} else if ended {
				fmt.Fprintf(os.Stderr, "paperboat-updated: the update attempt failed %d times and was ended; run `pb update status`: %v\n", maxActivationFailures, err)
				return nil // retired: restarting this helper would find no handoff
			}
		}
		if !errors.Is(err, errCommitPending) {
			return err
		}
		state, stateErr := s.currentManager().TransactionState()
		if stateErr != nil {
			return errors.Join(err, stateErr)
		}
		timer := time.NewTimer(time.Until(state.CommitRetryAt))
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(err, ctx.Err())
		case <-timer.C:
		}
	}
}

// maxActivationFailures bounds the helper runs that end in an error (a recovery that keeps failing, a restored
// daemon that never becomes ready): the next attempts back off like the commit retry, and the last ends the
// attempt so its handoff stops holding uninstall and later updates.
const maxActivationFailures = 10

func activationRetryDelay(failures int) time.Duration {
	return min(5*time.Minute, 5*time.Second<<failures)
}

// waitForNextAttempt holds no lock while it waits out the backoff the last failure scheduled.
func (s *Service) waitForNextAttempt(ctx context.Context) error {
	handoff, err := readUnixHandoff(s.config.StateRoot)
	if err != nil || handoff == nil || !time.Now().Before(handoff.NextAttemptAt) {
		return nil
	}
	timer := time.NewTimer(time.Until(handoff.NextAttemptAt))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type stuckAttemptEnder interface {
	EndStuckAttempt(context.Context, bool) (bool, error)
}

// noteActivationFailure counts a failed helper run of a started attempt and schedules the next with backoff. The
// last allowed failure ends the attempt (journal idle, handoff retired) and reports true.
func (s *Service) noteActivationFailure(ctx context.Context, manager stuckAttemptEnder) (bool, error) {
	lock, err := unixActivationLock(s.config.StateRoot)
	if err != nil {
		return false, nil // another process owns the activation; it counts its own runs
	}
	defer lock.Close()
	handoff, err := readUnixHandoff(s.config.StateRoot)
	if err != nil || handoff == nil || !handoff.Started {
		return false, err
	}
	handoff.Failures++
	if handoff.Failures < maxActivationFailures {
		handoff.NextAttemptAt = time.Now().Add(activationRetryDelay(handoff.Failures))
		return false, writeUnixHandoff(s.config.StateRoot, handoff)
	}
	if _, err = manager.EndStuckAttempt(ctx, handoff.ParticipantsTouched); err != nil {
		return false, err
	}
	return true, retireUnixHandoff(ctx, s.config.StateRoot, s.config.ActivationController)
}

// helperLockWait bounds how long a starting activation helper waits for the activation lock: the queue path starts
// the helper's unit (systemctl start --no-block) while it still holds the lock, and the updater's startup repair and
// inventory hold it too, so a first attempt that failed at once leaned on systemd's restart (main e2e
// S8_interrupted_P3, 2026-12-07).
var helperLockWait = 30 * time.Second

func (s *Service) runActivationHelperOnce(ctx context.Context) (resultErr error) {
	lock, err := waitUnixActivationLock(ctx, s.config.StateRoot, helperLockWait)
	if err != nil {
		return err
	}
	lockHeld := true
	releaseLock := func() error {
		if !lockHeld {
			return nil
		}
		lockHeld = false
		return lock.Close()
	}
	defer func() { resultErr = errors.Join(resultErr, releaseLock()) }()
	handoff, err := readUnixHandoff(s.config.StateRoot)
	if err != nil {
		return err
	}
	if handoff == nil {
		return s.config.ActivationController.Retire(ctx)
	}
	var activationErr error
	diagnosticWritten := false
	defer func() {
		if !diagnosticWritten {
			writeActivationFailure(os.Stderr, errors.Join(activationErr, resultErr), handoff.Previous.Version, handoff.Candidate)
		}
	}()
	preferences, err := machineUpdateSettings(s.config.StateRoot, s.config.AutomaticUpdates, nil)
	if err != nil {
		return err
	}
	if !preferences.Enabled && !handoff.Manual && !handoff.Started {
		return retireUnixHandoff(ctx, s.config.StateRoot, s.config.ActivationController)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	expected := filepath.Join(s.config.StateRoot, "activation", "pb")
	if executable != expected || buildinfo.Version != handoff.Previous.Version {
		return ErrInvalidConfig
	}
	// Verify the persisted helper on every start, including native reboot retry.
	if err = verifyUnixExecutable(expected, handoff.Previous); err != nil {
		return err
	}
	readiness := &unixParticipantReadiness{participants: s.config.Participants, handoff: handoff}
	active, err := unixHandoffActive(s.config.StateRoot, handoff, s.config.Binary, s.config.LoadInstalledSource)
	if err != nil {
		return err
	}
	manager, err := s.newManagerForActivation(active, handoff.Manual, handoff.Force)
	if err != nil {
		return err
	}
	s.managerMu.Lock()
	s.manager = manager
	s.managerMu.Unlock()
	stateBefore, stateBeforeErr := manager.TransactionState()
	if stateBeforeErr != nil {
		return stateBeforeErr
	}
	if handoff.Started && stateBefore.Stage != updateflow.StageAwaitingApproval {
		err = manager.Recover(ctx)
	} else {
		handoff.Started = true
		if err = writeUnixHandoff(s.config.StateRoot, handoff); err != nil {
			return err
		}
		release, resolveErr := s.resolveUnixPreparedRelease(ctx, handoff, manager)
		if resolveErr != nil {
			// An earlier attempt that was rolled back consumed the approved payload, so this
			// start can never activate it. End the attempt (journal reset to idle, installation
			// left on the previous version) instead of failing the same way on every restart.
			abandoned, abandonErr := abandonCandidate(ctx, manager, resolveErr, s.config.LoadInstalledSource, s.recoverPrepared)
			if abandonErr != nil || !abandoned {
				return errors.Join(resolveErr, abandonErr)
			}
			err = resolveErr
		} else {
			if s.config.ApplyPrepared != nil {
				// Native replacement may stop participants before the signed gate
				// observes Active. Persist that ownership before entering it.
				handoff.ParticipantsTouched = true
				if err = writeUnixHandoff(s.config.StateRoot, handoff); err != nil {
					return err
				}
			}
			_, err = manager.Activate(ctx, release)
		}
	}
	activationErr = err
	state, stateErr := manager.TransactionState()
	if stateErr != nil {
		return errors.Join(err, stateErr)
	}
	if state.CommitPending {
		return errors.Join(err, errCommitPending)
	}
	if state.Stage != "idle" {
		return errors.Join(err, errors.New("update recovery remains pending"))
	}
	if handoff.ParticipantsTouched {
		// A reboot after the journal became idle can interrupt the final local
		// restart. Reprove the committed/restored installation before retirement.
		timeout := handoff.RecoveryTimeout
		if timeout <= 0 {
			timeout = 2 * time.Minute
		}
		recoveryCtx, cancel := freeze.WithTimeout(ctx, timeout)
		readinessErr := readiness.probe(recoveryCtx, state.ActiveVersion)
		cancel()
		if readinessErr != nil {
			return readinessErr
		}
	}
	if markErr := s.markRefusedActive(ctx, manager); markErr != nil {
		return markErr
	}
	// No participant restart is needed when staging failed before cutover.
	// After replacement, native validation has already proven exact processes.
	// The lock is held through retirement: a successor that queued in between would install its new
	// handoff while this helper still looks Running, so nothing would start it. The kernel frees the
	// flock if retirement stops this process.
	if diagnosticErr := errors.Join(activationErr, resultErr); diagnosticErr != nil && !diagnosticWritten {
		// Retirement can stop this native helper. Emit the bounded cause before
		// asking its supervisor to retire it.
		writeActivationFailure(os.Stderr, diagnosticErr, handoff.Previous.Version, handoff.Candidate)
		diagnosticWritten = true
	}
	resultErr = errors.Join(resultErr, retireUnixHandoff(ctx, s.config.StateRoot, s.config.ActivationController))
	return resultErr
}

func verifyUnixExecutable(path string, release workerupdate.Release) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() != release.Length {
		return workerupdate.ErrInvalidRelease
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err = io.Copy(digest, io.LimitReader(file, release.Length+1)); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != release.SHA256 {
		return workerupdate.ErrInvalidRelease
	}
	return nil
}

func removeUnixHandoff(root string) error {
	if err := os.Remove(unixHandoffPath(root)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncUnixDirectory(filepath.Join(root, "activation")); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(root, "activation", "pb")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncUnixDirectory(filepath.Join(root, "activation"))
}

// A cached or connected installation must regain readiness. Only an already
// empty installation whose sole failure is remote control-plane availability
// may preserve that same degraded state after local recovery.
func unixParticipantReady(probe UnixParticipantProbe, version string, baseline UnixParticipantProbe, requireInventory bool) error {
	if probe.UpdaterVersion != version {
		return participantFailure("updater_version", ErrParticipantReadiness)
	}
	if !baseline.Running {
		return nil
	}
	if !probe.Running {
		return participantFailure("daemon_stopped", ErrParticipantReadiness)
	}
	if probe.Version != version {
		return participantFailure("daemon_version", ErrParticipantReadiness)
	}
	if probe.State == "ready" {
		return nil
	}
	// A machine removed from its account (or signed out) waits for enrollment before and after; the
	// update must still land, as long as it is not worse than before.
	if baseline.State == "awaiting_enrollment" && probe.State == "awaiting_enrollment" {
		return nil
	}
	// An installation that was already unhealthy before the update, for a reason other than the
	// control plane being unreachable (a broken local access setup, say), can only be repaired by
	// updating it. The updater must work when the app is broken: the daemon has to come back
	// running the right version, not ready, or the fix could never reach the machine.
	if baseline.State == "degraded" && !baseline.ControlPlaneUnavailableOnly && probe.State == "degraded" {
		return nil
	}
	// An update needs no server: the daemon may come back degraded only because the control plane cannot be
	// reached (or refuses this version, the very case an update repairs), as long as it kept the machines it had
	// cached; it reconnects later (offline until revoked; update matrix S11, 2026-12-05: offline upgrades waited
	// for the server, then rolled back). Prior art: tailscale's client update restarts the unit with no server
	// step (clientupdate/clientupdate.go:948-1000).
	if probe.State == "degraded" && probe.ControlPlaneUnavailableOnly && probe.Machines >= baseline.Machines {
		return nil
	}
	return &activationFailure{phase: "participant", reason: "daemon_state", state: probe.State, cause: ErrParticipantReadiness}
}

func participantFailure(reason string, cause error) error {
	return &activationFailure{phase: "participant", reason: reason, cause: cause}
}

// The helper runs under native service supervision. This single bounded stderr
// record remains available even when the privacy-filtered diagnostic store
// cannot be written. No wrapped error or arbitrary probe value is formatted.
func writeActivationFailure(writer io.Writer, err error, previous, candidate string) {
	if err == nil {
		return
	}
	phase, reason, state := "activation", "failed", "none"
	var failure *activationFailure
	if errors.As(err, &failure) {
		if failurePart.MatchString(failure.state) {
			state = failure.state
		}
		switch failure.phase + "/" + failure.reason {
		case "health/owner_identity", "health/heartbeat_missing", "health/heartbeat_stale", "health/endpoint_invalid", "health/request_invalid", "health/transport", "health/http_redirect", "health/http_status", "health/http_body", "health/http_not_live", "participant/updater_version", "participant/daemon_stopped", "participant/daemon_version", "participant/daemon_state", "participant/probe", "participant/restart_daemon":
			phase, reason = failure.phase, failure.reason
		}
	}
	classification := "failure"
	var timeout interface{ Timeout() bool }
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		classification = "timeout"
	} else if errors.Is(err, context.Canceled) {
		classification = "canceled"
	}
	validVersion := func(value string) string {
		if len(value) <= 64 && exactReleasePattern.MatchString(value) {
			return value
		}
		return "unknown"
	}
	chain, cause, sentinels := activationErrorChain(err)
	_, _ = fmt.Fprintf(writer, "paperboat-update-failure phase=%s reason=%s state=%s previous=%s candidate=%s classification=%s chain=%s io=%s sentinels=%s\n", phase, reason, state, validVersion(previous), validVersion(candidate), classification, chain, cause, sentinels)
}

var (
	errorTypeName = regexp.MustCompile(`^[*A-Za-z0-9_./]{1,80}$`)
	fileOperation = regexp.MustCompile(`^[a-z]{1,16}$`)
	errnoNameRE   = regexp.MustCompile(`^E[A-Z0-9]{1,16}$`)
	failurePart   = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

// activationErrorChain names the Go types along a bounded walk of the error tree, never their
// messages or values, so a failure that carries no finite phase still shows which step produced it
// (for example *exec.ExitError or hostinstall.errLifecycle...) without leaking paths or credentials.
// The second result names the first file operation and system error in the tree (for example
// "lstat:ENOENT"), or "none"; the path itself is never included.
func activationErrorChain(err error) (string, string, string) {
	queue := []error{err}
	seen := map[string]bool{}
	var names []string
	operation, errno := "", ""
	var matched []string
	for visited := 0; len(queue) > 0 && visited < 24 && len(names) < 8; visited++ {
		current := queue[0]
		queue = queue[1:]
		if current == nil {
			continue
		}
		if name := fmt.Sprintf("%T", current); errorTypeName.MatchString(name) && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
		if named, ok := current.(interface{ GateOperationName() string }); ok && fileOperation.MatchString(named.GateOperationName()) {
			if label := "GateOperation_" + named.GateOperationName(); !slices.Contains(matched, label) {
				matched = append(matched, label)
			}
		}
		for _, known := range knownActivationSentinels {
			if reflect.TypeOf(current).Comparable() && current == known.err && !slices.Contains(matched, known.name) {
				matched = append(matched, known.name)
			}
		}
		switch typed := current.(type) {
		case *fs.PathError:
			if operation == "" && fileOperation.MatchString(typed.Op) {
				operation = typed.Op
			}
		case syscall.Errno:
			if errno == "" {
				errno = unix.ErrnoName(typed)
				if !errnoNameRE.MatchString(errno) {
					errno = "errno" + strconv.Itoa(int(typed))
				}
			}
		}
		switch wrapped := current.(type) {
		case interface{ Unwrap() error }:
			queue = append(queue, wrapped.Unwrap())
		case interface{ Unwrap() []error }:
			queue = append(queue, wrapped.Unwrap()...)
		}
	}
	cause := "none"
	if operation != "" || errno != "" {
		cause = operation + ":" + errno
	}
	sentinels := "none"
	if len(matched) > 0 {
		sentinels = strings.Join(matched, ",")
	}
	if len(names) == 0 {
		return "none", cause, sentinels
	}
	return strings.Join(names, ","), cause, sentinels
}

// Sentinel errors carry fixed text, so naming the ones present in a failure says which step
// failed even though every one of them has the same Go type.
var knownActivationSentinels = []struct {
	name string
	err  error
}{
	{"ActivationGate", workerupdate.ErrActivationGate},
	{"Blocked", workerupdate.ErrBlocked},
	{"ApprovalRequired", workerupdate.ErrApprovalRequired},
	{"PreparedCandidate", workerupdate.ErrPreparedCandidate},
	{"InvalidRelease", workerupdate.ErrInvalidRelease},
	{"Quarantined", workerupdate.ErrQuarantined},
	{"HostdActivationProvider", workerupdate.ErrHostdActivationProvider},
	{"LifecycleUncertain", service.ErrLifecycleUncertain},
	{"LifecycleNotReady", service.ErrLifecycleNotReady},
	{"ParticipantReadiness", ErrParticipantReadiness},
	{"InstallationPending", ErrInstallationPending},
	{"StagedPayloadConsumed", workerupdate.ErrStagedPayloadConsumed},
	{"PreparedPayloadChanged", workerupdate.ErrPreparedPayloadChanged},
	{"PreparedWrongTarget", workerupdate.ErrPreparedWrongTarget},
}

type unixParticipantReadiness struct {
	participants UnixParticipants
	handoff      *unixActivationHandoff
}

// waitReady polls the restarted daemon until it is ready for version. For a candidate, a daemon
// degraded for a local reason fails once it outlasts ParticipantSettle. Recovery to the previous version
// keeps polling on any failure.
func (g *unixParticipantReadiness) waitReady(ctx context.Context, version string, candidate bool) error {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var last error
	var settle DegradedSettle
	wait := ParticipantNotReady
	for {
		probe, err := probeParticipants(ctx, g.participants)
		if err != nil {
			wait, last = ParticipantNotReady, participantFailure("probe", errors.Join(ErrParticipantReadiness, err))
		} else if wait, last = ClassifyParticipant(probe, version, g.handoff.Baseline, g.handoff.RequireInventory); wait == ParticipantReadyNow {
			return nil
		} else if wait = settle.Wait(wait, time.Now()); candidate && wait == ParticipantDegradedLocally {
			return errors.Join(ErrParticipantReadiness, last)
		}
		select {
		case <-ctx.Done():
			return errors.Join(ErrParticipantReadiness, last, ctx.Err())
		case <-ticker.C:
		}
	}
}

// participantProbeTimeout bounds one daemon probe. A probe answers in well under a second; one that hung (its
// child pb daemon __update-probe stuck right after the machine guard restarted) used to hold the whole
// RecoveryTimeout and roll back a healthy automatic update (main e2e S1_healthy_P3, issue #141). A bounded
// attempt is killed and the wait probes again. A variable for tests.
var participantProbeTimeout = 10 * time.Second

// probeParticipants is one bounded daemon probe.
func probeParticipants(ctx context.Context, participants UnixParticipants) (UnixParticipantProbe, error) {
	ctx, cancel := context.WithTimeout(ctx, participantProbeTimeout)
	defer cancel()
	return participants.Probe(ctx)
}

// retryProbeParticipants probes until one bounded probe answers or ctx ends, for single observations taken where
// the daemon can be briefly unresponsive (just after the machine guard restarted); it returns the last error.
func retryProbeParticipants(ctx context.Context, participants UnixParticipants) (UnixParticipantProbe, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		probe, err := probeParticipants(ctx, participants)
		if err == nil {
			return probe, nil
		}
		select {
		case <-ctx.Done():
			return probe, errors.Join(err, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (g *unixParticipantReadiness) probe(ctx context.Context, version string) error {
	probe, err := retryProbeParticipants(ctx, g.participants)
	if err != nil {
		return participantFailure("probe", errors.Join(ErrParticipantReadiness, err))
	}
	return unixParticipantReady(probe, version, g.handoff.Baseline, g.handoff.RequireInventory)
}

// uninstallLockWait bounds how long uninstall waits for the activation lock
// after stopping the helper; short holders (check, download) finish well inside it.
var uninstallLockWait = 60 * time.Second

const uninstallLockPoll = 200 * time.Millisecond

// LockUnixActivationForUninstall holds the same ownership lock through native
// job removal and installed-file deletion. An update whose helper holds the
// lock (the post-update health check holds it for its whole stability window)
// is taken over: stopHelper retires the activation job so nothing restarts it
// and waits for the helper process to exit, then uninstall takes the lock. The
// helper is never killed while uninstall runs alongside it, and with its job
// retired no rollback can start after uninstall (G-25: uninstall during the
// health check failed at uninstall_lock).
func LockUnixActivationForUninstall(ctx context.Context, root string, stopHelper func(context.Context) error) (io.Closer, error) {
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	lock, err := unixActivationLock(root)
	if errors.Is(err, ErrActivationPending) && stopHelper != nil {
		if stopErr := stopHelper(ctx); stopErr != nil {
			return nil, fmt.Errorf("stop the pending update before uninstalling: %w", errors.Join(err, stopErr))
		}
		lock, err = waitUnixActivationLock(ctx, root, uninstallLockWait)
	}
	if errors.Is(err, ErrActivationPending) {
		return nil, fmt.Errorf("finish the pending update before uninstalling: %w", err)
	}
	if err != nil {
		return nil, err
	}
	if _, err := readUnixHandoff(root); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func waitUnixActivationLock(ctx context.Context, root string, wait time.Duration) (*os.File, error) {
	deadline := time.Now().Add(wait)
	ticker := time.NewTicker(uninstallLockPoll)
	defer ticker.Stop()
	for {
		lock, err := unixActivationLock(root)
		if !errors.Is(err, ErrActivationPending) || !time.Now().Before(deadline) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ErrActivationPending, ctx.Err())
		case <-ticker.C:
		}
	}
}

// RetireUnixActivationForUninstall drops any activation handoff, committed or not, so uninstall can finish from a
// half-switched update: the helper that owned it was killed or cannot finish (2026-11-26: an interrupted stability
// window left uninstall failing at uninstall_recover forever). Uninstall removes every generation and file anyway,
// so there is nothing left for the helper to restore. The caller holds the lock from LockUnixActivationForUninstall.
func RetireUnixActivationForUninstall(ctx context.Context, root string, controller UnixActivationController) error {
	if ctx == nil || controller == nil {
		return ErrInvalidConfig
	}
	h, err := readUnixHandoff(root)
	if err != nil || h == nil {
		return err
	}
	return retireUnixHandoff(ctx, root, controller)
}

func retireUnixHandoff(ctx context.Context, root string, controller UnixActivationController) error {
	if err := controller.Retire(ctx); err != nil {
		return err
	}
	return removeUnixHandoff(root)
}

// A busy manual activation retains only its original version's cohort override.
// Every retry resolves fresh signed metadata and still enforces revocation,
// deferral, expiry, hashes and the current deployment policy.
func resolveQueuedRelease(ctx context.Context, manual bool, journal updateflow.Journal, automatic, explicit workerupdate.Resolver) (workerupdate.Release, bool, bool, error) {
	deferred := journal.BlockedReason == autoupdate.BlockedActiveTerminalSessions && journal.DeferredManual
	effectiveManual := manual || deferred
	resolver := automatic
	if effectiveManual {
		resolver = explicit
	}
	release, found, err := resolver(ctx)
	if err == nil && deferred && !manual && (!found || release.Version != journal.RequiredVersion) {
		return workerupdate.Release{}, false, effectiveManual, errors.New("deferred manual update is no longer the current eligible signed release; run pb update to choose a new release")
	}
	return release, found, effectiveManual, err
}

// UnixLegacyRollback recognizes only the exact protected preactivation source
// whose descriptor absence was recorded before native target replacement.
func UnixLegacyRollback(root string, release workerupdate.Release) (bool, error) {
	handoff, err := readUnixHandoff(root)
	if err != nil {
		return false, err
	}
	if handoff == nil || !handoff.OwnerProvenanceRecorded || handoff.PriorOwnerRecorded {
		return false, nil
	}
	previous := handoff.Previous
	return release.Version == previous.Version && release.SHA256 == previous.SHA256 && release.Length == previous.Length && release.Platform == previous.Platform && release.Architecture == previous.Architecture, nil
}

// errNativeActivationStarted marks a resolve failure after native activation began. The native
// installation owns the machine then and its recovery must run, so the attempt is never abandoned.
var errNativeActivationStarted = errors.New("native activation already started")

type candidateAbandoner interface {
	AbandonUnavailableCandidate(context.Context) (bool, error)
	AbandonSupersededCandidate(context.Context) (bool, error)
	EndRevokedCommittedCandidate(context.Context, installsource.Source) (bool, error)
	EndRecoveredCandidate(context.Context, installsource.Source) (bool, error)
}

// recoverNativeAttempt undoes an interrupted native replacement and returns the source that stands afterwards.
type recoverNativeAttempt func(context.Context) (installsource.Source, error)

// abandonCandidate ends an approved attempt that can never activate and cannot succeed on a retry:
// its payload is gone, or a newer release or a revocation ruled it out. After native activation began, a policy
// refusal of the candidate leaves nothing to retry either: when the native owner already committed it
// (installed returns that source) the attempt ends on it; otherwise recover undoes the half-done replacement
// (the baseline was the running version, so a refused one is put back like any other) and
// the attempt ends on the restored version (finishUnixHandoff then records recovery_required when policy refuses
// that one). Any other
// cause (a network error, a timeout) is not abandoned and retries.
func abandonCandidate(ctx context.Context, manager candidateAbandoner, cause error, installed func() (installsource.Source, error), recover recoverNativeAttempt) (bool, error) {
	switch {
	case errors.Is(cause, errNativeActivationStarted):
		if !errors.Is(cause, workerupdate.ErrReleaseRevoked) || installed == nil {
			return false, nil
		}
		source, err := installed()
		if err == nil {
			return manager.EndRevokedCommittedCandidate(ctx, source)
		}
		if !errors.Is(err, ErrInstallationPending) || recover == nil {
			return false, nil // unreadable: retry
		}
		restored, err := recover(ctx)
		if err != nil {
			return false, err
		}
		if ended, err := manager.EndRevokedCommittedCandidate(ctx, restored); ended || err != nil {
			return ended, err // recovery found the candidate committed
		}
		return manager.EndRecoveredCandidate(ctx, restored)
	case errors.Is(cause, workerupdate.ErrPreparedCandidate):
		return manager.AbandonUnavailableCandidate(ctx)
	case errors.Is(cause, ErrCandidateChanged), errors.Is(cause, workerupdate.ErrReleaseRevoked):
		return manager.AbandonSupersededCandidate(ctx)
	}
	return false, nil
}

// reevaluateActivePolicy asks again whether signed policy refuses the active version; the answer of the helper's own
// lookup may have been unknown. An unknown answer here is not an error: the check's own resolution reports a
// failing lookup.
func (s *Service) reevaluateActivePolicy(ctx context.Context) {
	manager := s.currentManager()
	if manager == nil {
		return
	}
	// The signed lookup runs without the activation lock (offline it hangs to its deadline, and a held lock refused
	// every local update as busy: S11, 2026-12-05); only the write takes it, and waits for the next check while an
	// activation holds it.
	var version string
	var refused bool
	if _, err := manager.MarkActiveRefused(ctx, func(active workerupdate.Release) bool {
		version, refused = active.Version, s.refusedByPolicy(ctx, active)
		return false
	}); err != nil || !refused {
		return
	}
	lock, err := unixActivationLock(s.config.StateRoot)
	if err != nil {
		return
	}
	defer lock.Close()
	if handoff, err := readUnixHandoff(s.config.StateRoot); err != nil || handoff != nil || s.refreshManager() != nil {
		return
	}
	_, _ = s.currentManager().MarkActiveRefused(ctx, func(active workerupdate.Release) bool { return active.Version == version })
}

// markRefusedActive records release_revoked when signed policy refuses the active version (a recovery put back a
// revoked previous version, or the installed one was revoked mid-attempt). It runs when the helper finishes and in
// every update check (reevaluateActivePolicy), so a lookup that fails now (network, expired metadata) changes
// nothing and is asked again at the next check.
func (s *Service) markRefusedActive(ctx context.Context, manager *workerupdate.Manager) error {
	_, err := manager.MarkActiveRefused(ctx, func(active workerupdate.Release) bool { return s.refusedByPolicy(ctx, active) })
	return err
}

func (s *Service) refusedByPolicy(ctx context.Context, active workerupdate.Release) bool {
	if active.LocalSource != nil && active.LocalSource.Distribution != installsource.Official {
		return false // a custom build is not bound by signed policy
	}
	return errors.Is(s.authorize(ctx, active.Version, active.Platform, active.Architecture), workerupdate.ErrReleaseRevoked)
}

func (s *Service) resolveUnixPreparedRelease(ctx context.Context, handoff *unixActivationHandoff, manager *workerupdate.Manager) (workerupdate.Release, error) {
	var original workerupdate.Release
	var nativeStarted bool
	if s.config.ApplyPrepared != nil && s.config.NativeRecoveryStarted != nil {
		signed, payload, err := manager.PreparedRelease(ctx)
		if err != nil {
			return workerupdate.Release{}, err
		}
		original = signed
		candidate, err := workerupdate.PreparedCandidateForRelease(signed)
		if err != nil {
			return workerupdate.Release{}, err
		}
		if candidate.ID != handoff.ApprovalID || signed.Version != handoff.Candidate {
			return workerupdate.Release{}, ErrCandidateChanged
		}
		nativeStarted, err = s.config.NativeRecoveryStarted(ctx, handoff.Previous, payload)
		if err != nil {
			return workerupdate.Release{}, err
		}
	}
	resolve := s.source.ResolveManual
	if !handoff.Manual {
		resolve = s.source.Resolve
	}
	return resolveUnixActivationRelease(ctx, handoff, original, nativeStarted, resolve, s.authorize)
}

// Native progress fixes the original approval; ordinary queued work still uses
// current eligibility. Both paths retain exact approval identity. Only the candidate's authorization matters:
// recovery restores the previous version because it was the running one, whether or not policy still allows it.
func resolveUnixActivationRelease(ctx context.Context, handoff *unixActivationHandoff, original workerupdate.Release, nativeStarted bool, resolve func(context.Context) (workerupdate.Release, bool, error), authorize func(context.Context, string, string, string) error) (workerupdate.Release, error) {
	release := original
	if nativeStarted {
		if err := authorize(ctx, release.Version, release.Platform, release.Architecture); err != nil {
			return workerupdate.Release{}, errors.Join(errNativeActivationStarted, err)
		}
	} else {
		var found bool
		var err error
		release, found, err = resolve(ctx)
		if err != nil {
			return workerupdate.Release{}, err
		}
		if !found {
			return workerupdate.Release{}, ErrCandidateChanged
		}
	}
	candidate, err := workerupdate.PreparedCandidateForRelease(release)
	if err != nil {
		return workerupdate.Release{}, err
	}
	if candidate.ID != handoff.ApprovalID || release.Version != handoff.Candidate {
		return workerupdate.Release{}, ErrCandidateChanged
	}
	return release, nil
}

// ParticipantReady reports whether the enrolled user's daemon (and the updater) came back usable on
// version, given how it was before the change. A daemon that was already unhealthy for a local reason
// only has to run the right version; see unixParticipantReady.
func ParticipantReady(probe UnixParticipantProbe, version string, baseline UnixParticipantProbe, requireInventory bool) error {
	return unixParticipantReady(probe, version, baseline, requireInventory)
}

// ParticipantWait is what one probe of a restarted daemon means for an update that waits for it.
type ParticipantWait int

const (
	// ParticipantNotReady: not running the version yet, still starting, or not probed; keep waiting.
	ParticipantNotReady ParticipantWait = iota
	// ParticipantReadyNow: ready by the readiness rule (unixParticipantReady).
	ParticipantReadyNow
	// ParticipantDegradedLocally: the new version runs and is degraded for another reason.
	ParticipantDegradedLocally
)

// ParticipantSettle is how long a new daemon may stay degraded locally before an update gives up on it. The
// daemon retries its failing steps (local access through the machine guard, machine services) with backoff,
// and under load the first attempt times out; a break that persists past the window still fails the update.
// A variable only so tests can shorten it.
var ParticipantSettle = 15 * time.Second

// DegradedSettle holds back ParticipantDegradedLocally until it has lasted ParticipantSettle.
type DegradedSettle struct{ since time.Time }

// Wait returns wait, except that a degraded answer inside the settle window means keep waiting.
func (s *DegradedSettle) Wait(wait ParticipantWait, now time.Time) ParticipantWait {
	if wait != ParticipantDegradedLocally {
		s.since = time.Time{}
		return wait
	}
	if s.since.IsZero() {
		s.since = now
	}
	if now.Sub(s.since) < ParticipantSettle {
		return ParticipantNotReady
	}
	return wait
}

// ClassifyParticipant applies the readiness rule to one probe; supplied and signed updates share it.
// The error is the readiness failure for any result but ParticipantReadyNow.
func ClassifyParticipant(probe UnixParticipantProbe, version string, baseline UnixParticipantProbe, requireInventory bool) (ParticipantWait, error) {
	err := unixParticipantReady(probe, version, baseline, requireInventory)
	switch {
	case err == nil:
		return ParticipantReadyNow, nil
	case probe.Running && probe.Version == version && probe.State == "degraded":
		return ParticipantDegradedLocally, err
	default:
		return ParticipantNotReady, err
	}
}

// unixReleaseQuarantined refuses a release whose activation was rolled back on this machine, for an automatic update
// and an explicit `pb update` alike (Windows: windowsReleaseQuarantined). A newer release installs normally.
func unixReleaseQuarantined(state workerupdate.TransactionState, version string, _ bool) error {
	if state.Quarantined && state.CandidateVersion == version {
		return workerupdate.ErrQuarantined
	}
	return nil
}
