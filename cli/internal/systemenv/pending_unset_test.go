package systemenv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
)

// failingUnset refuses the next fails Unset calls, then records every unset name.
type failingUnset struct {
	fakeManager
	fails int
}

func (m *failingUnset) Unset(ctx context.Context, names []string) error {
	if m.fails > 0 {
		m.fails--
		return errManagerSlow
	}
	return m.fakeManager.Unset(ctx, names)
}

// assertPending checks the raw pending file (spelled out, not PendingPath): each name maps to SHA-256 hashes
// of values we set, the file is pb's alone (0600), and secret itself is in no file and not served by Values().
func assertPending(t *testing.T, e Env, names, secret string) {
	t.Helper()
	data, err := os.ReadFile(e.RecordPath() + ".pending")
	var got map[string][]string
	if err != nil || json.Unmarshal(data, &got) != nil || strings.Join(sortedNames(got), ",") != names || strings.Contains(string(data), secret) {
		t.Fatalf("pending file %q %v, want names %s", data, err, names)
	}
	for name, hashes := range got {
		for _, hash := range hashes {
			if len(hash) != 64 {
				t.Fatalf("pending %s holds %q, not a SHA-256", name, hash)
			}
		}
	}
	if info, err := os.Stat(e.RecordPath() + ".pending"); err != nil || goruntime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("pending file mode %v %v, want 0600", info, err)
	}
	if record, err := os.ReadFile(e.RecordPath()); err == nil && strings.Contains(string(record), secret) {
		t.Fatalf("record kept a revoked value: %s", record)
	}
	if strings.Contains(strings.Join(e.Values(), ","), secret) {
		t.Fatalf("values still served: %v", e.Values())
	}
}

func assertNoPending(t *testing.T, e Env) {
	t.Helper()
	if _, err := os.Lstat(e.RecordPath() + ".pending"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("pending file left after the unset went through: %v", err)
	}
}

// A refused unset on Remove still deletes the record with its values: nothing reads it as an install (a
// plain user gets their own scope, `pb env run` finds no record) and the next Remove unsets the names.
func TestRemoveRetriesAnUnsetTheManagerRefused(t *testing.T) {
	const secret = "remove-s3cret"
	e := rootEnv(t.TempDir())
	m := &failingUnset{}
	if _, err := e.Install(map[string]string{"API_KEY": secret, "B": "2"}, m); err != nil {
		t.Fatal(err)
	}
	m.fails = 1
	if _, err := e.Remove(m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("remove %v", err)
	}
	if _, err := e.ReadRecord(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("record after a refused unset: %v", err)
	}
	if user := e.forUser(filepath.Join(e.Root, "home")); user.Home == "" {
		t.Fatal("a plain user reads the machine scope of a removed install")
	}
	assertPending(t, e, "API_KEY,B", secret)
	if _, err := e.Remove(m); err != nil {
		t.Fatal(err)
	}
	if strings.Join(m.unset, ",") != "API_KEY,B" {
		t.Fatalf("unset %v", m.unset)
	}
	assertNoPending(t, e)
	if left := e.Leftovers(); len(left) != 0 {
		t.Fatalf("leftovers %v", left)
	}
}

// A refused unset on Decline still leaves the declined (empty) record, and the next Decline unsets the names.
func TestDeclineRetriesAnUnsetTheManagerRefused(t *testing.T) {
	const secret = "decline-s3cret"
	e := rootEnv(t.TempDir())
	m := &failingUnset{}
	if _, err := e.Install(map[string]string{"API_KEY": secret}, m); err != nil {
		t.Fatal(err)
	}
	m.fails = 1
	if _, err := e.Decline(m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("decline %v", err)
	}
	declined := `{"schema":"` + RecordSchema + `","files":[],"values":{}}`
	if got, err := os.ReadFile(e.RecordPath()); err != nil || string(got) != declined {
		t.Fatalf("record %s %v, want the declined record", got, err)
	}
	assertPending(t, e, "API_KEY", secret)
	if _, err := e.Decline(m); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(e.RecordPath()); err != nil || string(got) != declined || strings.Join(m.unset, ",") != "API_KEY" {
		t.Fatalf("record %s %v unset %v", got, err, m.unset)
	}
	assertNoPending(t, e)
}

// A name the vault dropped whose unset is refused is unset by the next install; its value is gone at once.
func TestInstallRetriesAnUnsetTheManagerRefused(t *testing.T) {
	const secret = "install-s3cret"
	e := rootEnv(t.TempDir())
	m := &failingUnset{}
	if _, err := e.Install(map[string]string{"A": "1", "OLD": secret}, m); err != nil {
		t.Fatal(err)
	}
	m.fails = 1
	if _, err := e.Install(map[string]string{"A": "1"}, m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("install %v", err)
	}
	assertPending(t, e, "OLD", secret)
	if _, err := e.Install(map[string]string{"A": "1"}, m); err != nil {
		t.Fatal(err)
	}
	if strings.Join(m.unset, ",") != "OLD" || strings.Join(e.Values(), ",") != "A=1" {
		t.Fatalf("unset %v values %v", m.unset, e.Values())
	}
	assertNoPending(t, e)
}

// observingUnset runs during inside each Unset, while the change still holds the lock.
type observingUnset struct {
	fakeManager
	during func()
}

func (m *observingUnset) Unset(ctx context.Context, names []string) error {
	m.during()
	return m.fakeManager.Unset(ctx, names)
}

// While the service manager unsets (up to the whole budget), the record no longer serves the values:
// Remove has deleted it, Decline has replaced it.
func TestTheRecordDropsTheValuesBeforeTheManagerUnsets(t *testing.T) {
	const secret = "during-s3cret"
	for name, change := range map[string]func(Env, Manager) ([]string, error){"remove": Env.Remove, "decline": Env.Decline} {
		e := rootEnv(t.TempDir())
		if _, err := e.Install(map[string]string{"API_KEY": secret}, &fakeManager{}); err != nil {
			t.Fatal(err)
		}
		m := &observingUnset{}
		m.during = func() {
			record, err := os.ReadFile(e.RecordPath())
			if name == "remove" && !errors.Is(err, fs.ErrNotExist) || strings.Contains(string(record), secret) {
				t.Errorf("%s: record during the unset %q %v", name, record, err)
			}
			if values := strings.Join(e.Values(), ","); strings.Contains(values, secret) {
				t.Errorf("%s: values served during the unset: %s", name, values)
			}
		}
		if _, err := change(e, m); err != nil || strings.Join(m.unset, ",") != "API_KEY" {
			t.Fatalf("%s: %v unset %v", name, err, m.unset)
		}
	}
}

// registryManager is the Windows machine environment in memory: it compares before it deletes.
type registryManager struct {
	env       map[string]string
	refuse    int
	refuseSet int
}

func (m *registryManager) Set(_ context.Context, values map[string]string) error {
	if m.refuseSet > 0 {
		m.refuseSet--
		return errManagerSlow
	}
	for name, value := range values {
		m.env[name] = value
	}
	return nil
}

func (m *registryManager) Unset(_ context.Context, names []string) error {
	for _, name := range names {
		delete(m.env, name)
	}
	return nil
}

func (m *registryManager) UnsetMatching(_ context.Context, hashes map[string][]string) error {
	if m.refuse > 0 {
		m.refuse--
		return errManagerSlow
	}
	for name, ours := range hashes {
		if value, ok := m.env[name]; ok && slices.Contains(ours, valueHash(value)) {
			delete(m.env, name)
		}
	}
	return nil
}

// A pending retry compares by the stored hash: a value an administrator changed since stays and leaves
// the pending file, an unchanged one is deleted. The raw pending file holds the hash, never the value.
func TestAPendingRetryLeavesAValueAnAdministratorChanged(t *testing.T) {
	const secretA, secretB = "admin-takes-s3cret", "still-ours-s3cret"
	e := rootEnv(t.TempDir())
	m := &registryManager{env: map[string]string{}}
	if _, err := e.Install(map[string]string{"A": secretA, "B": secretB}, m); err != nil {
		t.Fatal(err)
	}
	m.refuse = 1
	if _, err := e.Remove(m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("remove %v", err)
	}
	assertPending(t, e, "A,B", secretA)
	assertPending(t, e, "A,B", secretB)
	if raw, _ := os.ReadFile(e.RecordPath() + ".pending"); !strings.Contains(string(raw), valueHash(secretA)) {
		t.Fatalf("pending file %s lacks the hash of A's value", raw)
	}
	m.env["A"] = "set by an administrator"
	if _, err := e.Remove(m); err != nil {
		t.Fatal(err)
	}
	if m.env["A"] != "set by an administrator" {
		t.Fatalf("the retry deleted a value an administrator changed: %v", m.env)
	}
	if _, ok := m.env["B"]; ok {
		t.Fatalf("the retry left our unchanged value: %v", m.env)
	}
	assertNoPending(t, e)
}

// A pending entry with a bad hash, no hashes, too many or a name Install would not set is dropped, not the
// whole file.
func TestPendingEntriesAreValidated(t *testing.T) {
	e := rootEnv(t.TempDir())
	good := valueHash("v")
	tooMany, _ := json.Marshal(slices.Repeat([]string{good}, maxPendingHashes+1))
	body := `{"GOOD":["` + good + `"],"SHORT":["abc"],"NOTHEX":["` + good + `","` + strings.Repeat("z", 64) + `"],` +
		`"PATH":["` + good + `"],"EMPTY":[],"MANY":` + string(tooMany) + `}`
	if err := os.MkdirAll(filepath.Dir(e.PendingPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.PendingPath(), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := e.pendingUnset(); len(got) != 1 || strings.Join(got["GOOD"], ",") != good {
		t.Fatalf("pending %v", got)
	}
}

// Uninstall prunes the data directory only after Remove and the lock file are done: a refused unset keeps
// the pending file and with it the directory; the retry empties and removes both.
func TestUninstallPrunesTheDirOnlyOnceThePendingFileIsGone(t *testing.T) {
	e := rootEnv(t.TempDir())
	m := &failingUnset{}
	if _, err := e.Install(map[string]string{"A": "1"}, m); err != nil {
		t.Fatal(err)
	}
	m.fails = 1
	if _, err := e.Uninstall(m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("uninstall %v", err)
	}
	if _, err := os.Lstat(e.lockPath()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("lock file after uninstall: %v", err)
	}
	if left := e.Leftovers(); len(left) != 1 || left[0] != e.PendingPath() {
		t.Fatalf("leftovers %v, want the pending file alone", left)
	}
	if _, err := e.Uninstall(m); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(e.dataDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s left after the retry: %v", e.dataDir(), err)
	}
}

// Windows: Set fails after a value changed, so the machine environment still holds the old value; the
// pending file keeps its hash, and a later Remove deletes it instead of taking it for an administrator's.
func TestRemoveDeletesAnOldValueAFailedSetLeftBehind(t *testing.T) {
	const v0, v1 = "first-s3cret", "second-s3cret"
	e := rootEnv(t.TempDir())
	m := &registryManager{env: map[string]string{}}
	if _, err := e.Install(map[string]string{"X": v0}, m); err != nil {
		t.Fatal(err)
	}
	m.refuseSet = 1
	if _, err := e.Install(map[string]string{"X": v1}, m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("install %v", err)
	}
	assertPending(t, e, "X", v0)
	if m.env["X"] != v0 {
		t.Fatalf("fake manager %v", m.env)
	}
	if _, err := e.Remove(m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.env["X"]; ok {
		t.Fatalf("remove left the value a failed Set kept: %v", m.env)
	}
	assertNoPending(t, e)
}

// Once Set goes through, the earlier value's hash leaves the pending file.
func TestASetThatGoesThroughClearsTheEarlierValue(t *testing.T) {
	e := rootEnv(t.TempDir())
	m := &registryManager{env: map[string]string{}}
	if _, err := e.Install(map[string]string{"X": "v0"}, m); err != nil {
		t.Fatal(err)
	}
	m.refuseSet = 1
	if _, err := e.Install(map[string]string{"X": "v1"}, m); !errors.Is(err, errManagerSlow) {
		t.Fatalf("install %v", err)
	}
	if _, err := e.Install(map[string]string{"X": "v1"}, m); err != nil || m.env["X"] != "v1" {
		t.Fatalf("install %v manager %v", err, m.env)
	}
	assertNoPending(t, e)
}

// When the pending file cannot be written, nothing changes: the record keeps its values (so the next change
// still knows the names) and the manager is not called.
func TestAnUnwritablePendingFileChangesNothing(t *testing.T) {
	e := rootEnv(t.TempDir())
	m := &fakeManager{}
	if _, err := e.Install(map[string]string{"A": "1", "OLD": "x"}, m); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(e.PendingPath(), "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(e.RecordPath())
	if err != nil {
		t.Fatal(err)
	}
	changes := map[string]func() ([]string, error){
		"install": func() ([]string, error) { return e.Install(map[string]string{"A": "1"}, m) },
		"remove":  func() ([]string, error) { return e.Remove(m) },
		"decline": func() ([]string, error) { return e.Decline(m) },
	}
	for name, change := range changes {
		if _, err := change(); err == nil || !strings.Contains(err.Error(), "note the names to unset") {
			t.Fatalf("%s: %v", name, err)
		}
		if after, err := os.ReadFile(e.RecordPath()); err != nil || string(after) != string(before) {
			t.Fatalf("%s changed the record: %s %v", name, after, err)
		}
		if len(m.unset) != 0 {
			t.Fatalf("%s called the manager: %v", name, m.unset)
		}
	}
}

// Nine rotations whose Set all fail leave the manager holding v0, the last value it took. The bounded hash
// list keeps that oldest hash, so Remove still deletes v0 and still leaves an administrator's own value.
func TestRemoveDeletesTheLastValueTheManagerTookAfterManyFailedSets(t *testing.T) {
	e := rootEnv(t.TempDir())
	m := &registryManager{env: map[string]string{}}
	if _, err := e.Install(map[string]string{"X": "v0", "Y": "y0"}, m); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 9; i++ {
		m.refuseSet = 1
		v := fmt.Sprintf("v%d", i)
		if _, err := e.Install(map[string]string{"X": v, "Y": "y0"}, m); !errors.Is(err, errManagerSlow) {
			t.Fatalf("rotation %s: %v", v, err)
		}
	}
	if m.env["X"] != "v0" {
		t.Fatalf("fake manager %v", m.env)
	}
	m.env["Y"] = "set by an administrator"
	if _, err := e.Remove(m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.env["X"]; ok || m.env["Y"] != "set by an administrator" {
		t.Fatalf("after remove %v", m.env)
	}
	assertNoPending(t, e)
}
