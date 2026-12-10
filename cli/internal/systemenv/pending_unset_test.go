package systemenv

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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

// assertPending checks the raw pending file (spelled out, not PendingPath): each name maps to the SHA-256 of
// the value we set and secret itself is in no file and not served by Values().
func assertPending(t *testing.T, e Env, names, secret string) {
	t.Helper()
	data, err := os.ReadFile(e.RecordPath() + ".pending")
	var got map[string]string
	if err != nil || json.Unmarshal(data, &got) != nil || strings.Join(sortedNames(got), ",") != names || strings.Contains(string(data), secret) {
		t.Fatalf("pending file %q %v, want names %s", data, err, names)
	}
	for name, hash := range got {
		if len(hash) != 64 {
			t.Fatalf("pending %s holds %q, not a SHA-256", name, hash)
		}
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
	env    map[string]string
	refuse int
}

func (m *registryManager) Set(_ context.Context, values map[string]string) error {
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

func (m *registryManager) UnsetMatching(_ context.Context, hashes map[string]string) error {
	if m.refuse > 0 {
		m.refuse--
		return errManagerSlow
	}
	for name, hash := range hashes {
		if value, ok := m.env[name]; ok && valueHash(value) == hash {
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

// A pending file with a bad hash or a name Install would not set drops those entries, not the whole file.
func TestPendingEntriesAreValidated(t *testing.T) {
	e := rootEnv(t.TempDir())
	good := valueHash("v")
	body := `{"GOOD":"` + good + `","SHORT":"abc","NOTHEX":"` + strings.Repeat("z", 64) + `","PATH":"` + good + `"}`
	if err := os.MkdirAll(filepath.Dir(e.PendingPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.PendingPath(), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := e.pendingUnset(); len(got) != 1 || got["GOOD"] != good {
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
