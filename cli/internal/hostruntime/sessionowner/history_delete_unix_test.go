//go:build linux || darwin

package sessionowner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// historyFixture is a machine after an update: the active owner has no terminals, and the ended one left its store.
type historyFixture struct {
	old    Descriptor
	remote *session.RemoteManager
}

func newHistoryFixture(t *testing.T, catalogued bool, records ...store.Session) historyFixture {
	t.Helper()
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), shorttemp.Dir(t))) // the socket path stays under 100 bytes
	oldGeneration, activeGeneration := strings.Repeat("1", 32), strings.Repeat("2", 32)
	active := covRuntimeSessionsDescriptor(t, activeGeneration, SessionsEndpoint(activeGeneration))
	if err := os.Chmod(active.RuntimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	old := active
	old.Generation, old.Endpoint = oldGeneration, SessionsEndpoint(oldGeneration)
	for _, d := range []Descriptor{old, active} {
		if err := prepareCatalogCapability(d); err != nil {
			t.Fatal(err)
		}
	}
	durable, err := store.Open(t.Context(), store.Config{Root: old.StoreRoot()})
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		record.Name, record.Columns, record.Rows, record.Generation = record.ID, 80, 24, 1
		if err := durable.CreateSession(t.Context(), record); err != nil {
			t.Fatal(err)
		}
	}
	if err := durable.Close(); err != nil {
		t.Fatal(err)
	}
	owner := Owner{Descriptor: active, Identity: workloadbridge.OwnerIdentity{Schema: Schema, Generation: activeGeneration, ExecutableSHA256: active.Source.SHA256},
		Call: func(_ context.Context, op string, _ json.RawMessage) (json.RawMessage, error) {
			if op == "List" {
				return json.RawMessage(`{"V0":[]}`), nil
			}
			return nil, session.ErrSessionUnknown
		}}
	owners := map[string]Owner{activeGeneration: owner}
	if catalogued {
		owners[oldGeneration] = Owner{Descriptor: old}
	}
	router, err := NewRouter(activeGeneration, owners, 8, func(_ context.Context, generation string) (Owner, error) {
		if generation != activeGeneration {
			return Owner{}, session.ErrOwnerUnavailable // its build is gone
		}
		return owner, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	router.archive = func(ctx context.Context, generation string, _ bool) (workloadbridge.ArchiveMetadata, error) {
		snapshots, stopped := stoppedSnapshots(readHistory(t, old, session.MaxListedRecords, workloadbridge.MaxBodyBytes/2))
		return workloadbridge.ArchiveMetadata{Generation: generation, Available: stopped, Snapshots: snapshots}, nil
	}
	router.deleteArchived = func(ctx context.Context, id string) (workloadbridge.ArchiveDeletion, error) {
		return DeleteArchived(ctx, active, id)
	}
	remote, err := router.Service()
	if err != nil {
		t.Fatal(err)
	}
	return historyFixture{old: old, remote: remote}
}

func readHistory(t *testing.T, d Descriptor, maximum, maximumBytes int) []store.Session {
	t.Helper()
	durable, err := store.OpenReadOnly(t.Context(), d.StoreRoot())
	if err != nil {
		t.Fatal(err)
	}
	defer durable.Close()
	records, _, err := durable.BoundedSessionMetadata(t.Context(), maximum, maximumBytes)
	if err != nil {
		t.Fatal(err)
	}
	return records
}

func (f historyFixture) kept(t *testing.T) (ids []string) {
	for _, record := range readHistory(t, f.old, 100, 1<<30) {
		ids = append(ids, record.ID)
	}
	return ids
}

// The machine tells the server that a terminal is deleted only when its history is gone, also when no list names it: each
// of these once answered "unknown", which the server took as deleted, or never deleted it.
func TestDeleteReachesTheHistoryOfAnEndedOwner(t *testing.T) {
	kept := store.Session{ID: "kept", CWD: "/", State: "closed"}
	for name, test := range map[string]struct {
		catalogued bool
		record     store.Session
	}{
		"its process cannot start":              {true, store.Session{ID: "gone", CWD: "/", State: "running"}},
		"its history is over 4 MB":              {true, store.Session{ID: "gone", CWD: "/" + strings.Repeat("a", 5<<20), State: "closed"}},
		"its record cannot be listed":           {true, store.Session{ID: "gone", CWD: "/", State: "deleted"}},
		"an update removed it from the catalog": {false, store.Session{ID: "gone", CWD: "/", State: "closed"}},
		"it is listed":                          {true, store.Session{ID: "gone", CWD: "/", State: "closed"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHistoryFixture(t, test.catalogued, kept, test.record)
			if err := f.remote.Delete("gone"); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if ids := f.kept(t); !slices.Equal(ids, []string{"kept"}) {
				t.Fatalf("the store holds %v, want only the other terminal", ids)
			}
			if err := f.remote.Delete("gone"); !errors.Is(err, session.ErrSessionUnknown) {
				t.Fatalf("delete of a terminal nobody has: %v", err)
			}
		})
	}
}

// While a store cannot be read, no delete says the terminal is gone; once it can, the delete finishes.
func TestDeleteWaitsForAHistoryThatCannotBeRead(t *testing.T) {
	f := newHistoryFixture(t, false, store.Session{ID: "gone", CWD: "/", State: "closed"})
	refused := func(why string) {
		t.Helper()
		if err := f.remote.Delete("gone"); err == nil || errors.Is(err, session.ErrSessionUnknown) {
			t.Fatalf("%s: %v; want an error that does not say unknown", why, err)
		}
	}
	unlock, err := LockStore(f.old)
	if err != nil {
		t.Fatal(err)
	}
	refused("its process still runs and does not answer")
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.old.StoreRoot(), "state.db")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("damaged ", 1024)), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("the database is damaged")
	if err := os.WriteFile(path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.remote.Delete("gone"); err != nil || len(f.kept(t)) != 0 {
		t.Fatalf("delete once the history can be read: %v, the store holds %v", err, f.kept(t))
	}
}

// A database that was set aside after damage can never be read again and may hold the deleted terminal: the first delete
// removes it, so neither that delete nor a later one waits for it. A file reset.go did not make stays.
func TestDeleteRemovesASetAsideHistory(t *testing.T) {
	f := newHistoryFixture(t, false, store.Session{ID: "first", CWD: "/", State: "closed"}, store.Session{ID: "second", CWD: "/", State: "closed"})
	active := filepath.Join(filepath.Dir(f.old.PrivateRoot()), strings.Repeat("2", 32))
	var copies []string
	for _, root := range []string{f.old.StoreRoot(), active} {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			copies = append(copies, filepath.Join(root, "state.db.reset-20261225T000000Z"+suffix))
		}
	}
	other := filepath.Join(active, "state.db.reset-notes")
	for _, path := range append(slices.Clone(copies), other) {
		if err := os.WriteFile(path, []byte("private"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"first", "second"} {
		if err := f.remote.Delete(id); err != nil {
			t.Fatalf("delete %s beside a set-aside history: %v", id, err)
		}
		for _, path := range copies {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s is still there after deleting %s: %v", filepath.Base(path), id, err)
			}
		}
	}
	if ids := f.kept(t); len(ids) != 0 {
		t.Fatalf("the store still holds %v", ids)
	}
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("a file that is no set-aside history was removed: %v", err)
	}
}
