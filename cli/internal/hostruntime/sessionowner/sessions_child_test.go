package sessionowner

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

func withSessionsState(t *testing.T) {
	t.Helper()
	restore := statedir.SetBaseForTest(t.TempDir(), t.TempDir())
	t.Cleanup(restore)
}

func TestVersionGenerationIsTheBuildDigestPrefix(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	generation, err := VersionGeneration(sha)
	if err != nil || generation != sha[:32] {
		t.Fatalf("generation = %q, %v", generation, err)
	}
	if _, err := VersionGeneration("abc"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("short digest: %v", err)
	}
}

// One owner per version (contract B10/C13): a second `__sessions` for the same version is refused on the lock; another
// version's owner runs beside it.
func TestSessionsLockIsPerVersion(t *testing.T) {
	withSessionsState(t)
	first := strings.Repeat("1", 32)
	release, err := LockSessions(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockSessions(first); !errors.Is(err, ErrSessionsRunning) {
		t.Fatalf("second owner of the same version: %v", err)
	}
	other, err := LockSessions(strings.Repeat("2", 32))
	if err != nil {
		t.Fatalf("owner of another version: %v", err)
	}
	if err := errors.Join(other(), release()); err != nil {
		t.Fatal(err)
	}
	again, err := LockSessions(first)
	if err != nil {
		t.Fatalf("after the owner ended: %v", err)
	}
	_ = again()
}

// `__sessions --stop` signals only owners whose lock is held; a pid file left by an owner that died is ignored. The
// catalog directory holds descriptors only (the catalog reads every entry as one).
func TestRunningSessionsPIDsListsOnlyLiveOwners(t *testing.T) {
	withSessionsState(t)
	live, dead := strings.Repeat("3", 32), strings.Repeat("4", 32)
	release, err := LockSessions(live)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for generation, pid := range map[string]int{live: 4242, dead: 4343} {
		if err := os.WriteFile(sessionsPath(generation, ".pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pids, err := RunningSessionsPIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(pids) != 1 || pids[0] != 4242 {
		t.Fatalf("pids = %v, want [4242]", pids)
	}
	if filepath.Dir(sessionsPath(live, ".lock")) == SessionsCatalogRoot() {
		t.Fatal("locks must not live in the catalog directory")
	}
}
