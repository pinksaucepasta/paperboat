package sessionowner

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// One-service design (contract C13): the login user's terminals are held by session owners, one per build version,
// each a `pb daemon __sessions` process with no service unit. An owner survives restarts of paperboatd and of the
// host child and updates; the host child reattaches to every owner in the catalog for its terminals and starts new
// terminals in the owner of its own version. An owner of an older version exits with its last terminal.

// SessionsInstance is the descriptor instance of every sessions owner.
const SessionsInstance = "system"

// ErrSessionsRunning is a second `pb daemon __sessions` for a version whose owner already runs (exit code 3).
var ErrSessionsRunning = errors.New("the Paperboat sessions process for this version is already running")

// ErrSessionsNotStarted is a sessions process that could not be started: no terminal or command runs until it does.
var ErrSessionsNotStarted = errors.New("starting the Paperboat sessions process failed, so terminals and commands are unavailable; run pb service restart, then pb doctor if it persists")

// VersionGeneration is the catalog name of the owner for a build: the first 32 hex digits of its SHA-256.
func VersionGeneration(sha256 string) (string, error) {
	if len(sha256) < 32 {
		return "", ErrInvalid
	}
	generation := strings.ToLower(sha256[:32])
	if !ValidGeneration(generation) {
		return "", ErrInvalid
	}
	return generation, nil
}

// SessionsCatalogRoot holds only the owners' descriptors (the catalog reads every entry as one), under the login
// user's runtime state. Locks, pids and endpoints are in SessionsRunDir.
func SessionsCatalogRoot() string { return filepath.Join(statedir.RuntimeDir(), "sessions") }

// SessionsRunDir holds the owners' locks, pid files and Unix endpoints.
func SessionsRunDir() string { return filepath.Join(statedir.RuntimeDir(), "sessions-run") }

func sessionsPath(generation, suffix string) string {
	return filepath.Join(SessionsRunDir(), generation+suffix)
}

// SessionsDescriptorPath is the descriptor of the owner for generation.
func SessionsDescriptorPath(generation string) string {
	return filepath.Join(SessionsCatalogRoot(), generation+".json")
}

// LockSessions takes the per-version lock of a sessions owner; ErrSessionsRunning when another process holds it.
// The kernel releases it when the owner dies.
func LockSessions(generation string) (release func() error, err error) {
	if !ValidGeneration(generation) {
		return nil, ErrInvalid
	}
	if err := os.MkdirAll(SessionsRunDir(), 0o700); err != nil {
		return nil, err
	}
	try, cancel := context.WithCancel(context.Background())
	cancel()
	release, err = filelock.Lock(try, sessionsPath(generation, ".lock"))
	if errors.Is(err, context.Canceled) {
		return nil, ErrSessionsRunning
	}
	if err != nil {
		return nil, err
	}
	// Whatever pid file is here belongs to an owner that ended: never let --stop signal it while this lock is held.
	if err := ignoreMissing(os.Remove(sessionsPath(generation, ".pid"))); err != nil {
		return nil, errors.Join(err, release())
	}
	return release, nil
}

// CollectEndedSessions removes the descriptors of owners that ended without unpublishing (a crash, a kill), so they
// never count against the catalog's limit. An owner whose lock is held is left alone.
func CollectEndedSessions() error {
	entries, err := os.ReadDir(SessionsRunDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		generation, ok := strings.CutSuffix(entry.Name(), ".lock")
		if !ok || !ValidGeneration(generation) || entry.IsDir() {
			continue
		}
		release, lockErr := LockSessions(generation)
		if lockErr != nil {
			continue // running, or not ours to judge
		}
		errs = append(errs, UnpublishSessions(generation), release())
	}
	return errors.Join(errs...)
}

// PublishSessions writes an owner's descriptor (owner-only) and its pid for `__sessions --stop`.
func PublishSessions(d Descriptor) error {
	if d.Validate() != nil {
		return ErrInvalid
	}
	if err := os.MkdirAll(SessionsRunDir(), 0o700); err != nil {
		return err
	}
	// Catalog.ReadAll fails past MaxCatalogEntries, which would cut every owner connection: refuse before that
	// (the old Catalog.Publish did).
	if others, err := OtherSessions(d.Generation); err != nil || len(others) >= MaxCatalogEntries-1 {
		return errors.Join(ErrInvalid, err)
	}
	if err := prepareSessionsCatalog(d); err != nil {
		return err
	}
	// The owner's private store and the capability the host child presents to it (as a catalog publish makes them).
	if err := prepareCatalogCapability(d); err != nil {
		return err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(sessionsPath(d.Generation, ".pid"), []byte(strconv.Itoa(os.Getpid())), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1}); err != nil {
		return err
	}
	return writeSessionsDescriptor(SessionsDescriptorPath(d.Generation), data, d)
}

// OtherSessions lists the generations of the descriptors published beside generation's own.
func OtherSessions(generation string) ([]string, error) {
	entries, err := os.ReadDir(SessionsCatalogRoot())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var others []string
	for _, entry := range entries {
		other, ok := strings.CutSuffix(entry.Name(), ".json")
		if ok && ValidGeneration(other) && other != generation && !entry.IsDir() {
			others = append(others, other)
		}
	}
	return others, nil
}

// UnpublishSessions removes an owner's descriptor and pid when it exits.
func UnpublishSessions(generation string) error {
	return errors.Join(ignoreMissing(os.Remove(SessionsDescriptorPath(generation))), ignoreMissing(os.Remove(sessionsPath(generation, ".pid"))))
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// RunningSessionsPIDs lists the pids of owners whose lock is held now (a pid file of an owner that died is skipped:
// its lock is free). It runs as the login user, so the pids can only be signalled within that account.
func RunningSessionsPIDs() ([]int, error) {
	entries, err := os.ReadDir(SessionsRunDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, entry := range entries {
		generation, ok := strings.CutSuffix(entry.Name(), ".pid")
		if !ok || !ValidGeneration(generation) || entry.IsDir() {
			continue
		}
		release, lockErr := LockSessions(generation)
		if lockErr == nil {
			_ = release() // nobody holds it: that owner is gone
			continue
		}
		if !errors.Is(lockErr, ErrSessionsRunning) {
			continue
		}
		raw, readErr := os.ReadFile(sessionsPath(generation, ".pid"))
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw)))
		if readErr != nil || parseErr != nil || pid <= 1 {
			continue
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

// SessionsServing reports whether a sessions owner of any version serves: its descriptor is published and its endpoint
// answers. It takes no lock, so it never makes a starting owner think it is a duplicate.
func SessionsServing() bool {
	entries, err := os.ReadDir(SessionsCatalogRoot())
	if err != nil {
		return false
	}
	for _, entry := range entries {
		generation, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !ValidGeneration(generation) {
			continue
		}
		if d, err := Read(SessionsDescriptorPath(generation)); err == nil && endpointServing(d.Endpoint) {
			return true
		}
	}
	return false
}

// WaitSessions waits until the owner for generation has published its descriptor and its endpoint exists.
func WaitSessions(ctx context.Context, generation string) error {
	if !ValidGeneration(generation) {
		return ErrInvalid
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		d, err := Read(SessionsDescriptorPath(generation))
		if err == nil {
			if endpointServing(d.Endpoint) {
				return nil
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
