package installation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

func (m testMachine) pages(ctx context.Context, machines *Machines, in PagesRequest) error {
	body, _ := json.Marshal(in)
	return machines.Pages(ctx, m.request("/v1/selfhost/installation/pages", body), body)
}

// The console moves from the server's machine to another one and back: the machine that had it keeps the name until the other one
// serves the page, and nobody else can take it.
// A new file storage on another machine becomes the server's, for the admin who made its line; nobody else can change it.
func TestAMachineGivesItsFileStorageOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	var gave []string
	atOnce := func() {}
	machines.UseStorage = func(ctx context.Context, operator string, keys installation.StorageKeys, given func(context.Context, *db.Tx) error) error {
		atOnce()
		return machines.Store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := given(ctx, tx); err != nil {
				return err
			}
			gave = append(gave, operator+" "+keys.AccessKey)
			return nil
		})
	}
	line := func(operator string, parts ...string) string {
		t.Helper()
		code, _, err := machines.CreateCode(ctx, operator, parts)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	server, other, watcher := newTestMachine(t), newTestMachine(t), newTestMachine(t)
	keys := PagesRequest{Storage: &installation.StorageKeys{Region: "garage", Bucket: "paperboat", AccessKey: "GK1", SecretKey: "s"}}
	if _, err := server.join(ctx, machines, line("", "server", "storage")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := machines.CreateCode(ctx, "operator_1", []string{"storage"}); !errors.Is(err, ErrRunsElsewhere) {
		t.Fatalf("a second storage beside the server's: %v", err)
	}
	if err := server.pages(ctx, machines, PagesRequest{Leave: []string{"storage"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := other.join(ctx, machines, line("operator_1", "storage")); err != nil {
		t.Fatal(err)
	}
	if _, err := watcher.join(ctx, machines, line("operator_1", "watcher")); err != nil {
		t.Fatal(err)
	}
	for _, m := range []testMachine{server, watcher} {
		if err := m.pages(ctx, machines, keys); !errors.Is(err, ErrMachine) {
			t.Fatalf("a machine without the storage gave its keys: %v", err)
		}
	}
	refused := keys
	refused.Serve = []string{"console"}
	if err := other.pages(ctx, machines, refused); !errors.Is(err, ErrMachine) || len(gave) > 0 {
		t.Fatalf("a refused request changed the storage: %v %v", gave, err)
	}
	atOnce = func() { // the same request a second time while the first one still tries the storage
		atOnce = func() {}
		if err := other.pages(ctx, machines, keys); err != nil {
			t.Error(err)
		}
	}
	for range 2 { // the first answer may get lost; an admin may have chosen another storage since
		if err := other.pages(ctx, machines, keys); err != nil || !slices.Equal(gave, []string{"operator_1 GK1"}) {
			t.Fatalf("%v %v", gave, err)
		}
	}
}

// The database opens for a new error tracker's machine while it gets ready and closes again when it never does or goes.
func TestTheErrorTrackersMachineOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	real := dialPage
	t.Cleanup(func() { dialPage = real })
	dialPage = func(context.Context, string) error { return nil }
	let := func(want string) {
		t.Helper()
		m, err := machines.TrackerMachine(ctx)
		if err != nil || (m == nil) != (want == "") || m != nil && (m.ID != want || m.Address != "203.0.113.7") {
			t.Fatalf("the database lets in %+v, want %q (%v)", m, want, err)
		}
	}
	later := func(d time.Duration) { // the machines sign with the real time, so the join gets older instead
		t.Helper()
		if _, err := machines.Store.Pool().Exec(ctx, `UPDATE paperboat.installation_join_codes SET used_at=used_at-$1::interval`, d); err != nil {
			t.Fatal(err)
		}
	}
	server, other := newTestMachine(t), newTestMachine(t)
	code, _, err := machines.CreateCode(ctx, "", []string{"server", "tracker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.join(ctx, machines, code); err != nil {
		t.Fatal(err)
	}
	let("")
	if _, _, err := machines.CreateCode(ctx, "operator_1", []string{"tracker"}); !errors.Is(err, ErrRunsElsewhere) {
		t.Fatalf("a second tracker: %v", err)
	}
	if err := server.pages(ctx, machines, PagesRequest{Leave: []string{"tracker"}}); err != nil {
		t.Fatal(err)
	}
	machines.OwnTracker = true
	if _, _, err := machines.CreateCode(ctx, "operator_1", []string{"tracker"}); !errors.Is(err, ErrOwnTracker) {
		t.Fatalf("a tracker beside the owner's: %v", err)
	}
	machines.OwnTracker = false
	if code, _, err = machines.CreateCode(ctx, "operator_1", []string{"tracker"}); err != nil {
		t.Fatal(err)
	}
	let("") // a command nobody ran opens nothing
	if _, err := other.join(ctx, machines, code); err != nil {
		t.Fatal(err)
	}
	let(other.id)
	later(trackerWait + time.Minute)
	let("")
	if err := other.pages(ctx, machines, PagesRequest{}); err != nil { // pbh apply again
		t.Fatal(err)
	}
	let(other.id)
	if err := other.pages(ctx, machines, PagesRequest{Serve: []string{"tracker"}}); err != nil {
		t.Fatal(err)
	}
	later(24 * time.Hour)
	let(other.id)
	if err := machines.Remove(ctx, "operator_1", other.id); err != nil {
		t.Fatal(err)
	}
	let("")
}

func TestThePagesMoveWithoutAGapOnPostgres(t *testing.T) {
	ctx, machines := machinesOnPostgres(t)
	machines.ClientAddressKey = "the-key"
	reachable := false
	real := dialPage
	t.Cleanup(func() { dialPage = real })
	dialPage = func(context.Context, string) error {
		if !reachable {
			return errors.New("closed")
		}
		return nil
	}
	line := func(operator string, parts ...string) string {
		t.Helper()
		code, _, err := machines.CreateCode(ctx, operator, parts)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	named := func(want string) {
		t.Helper()
		var got string
		if err := machines.Store.Pool().QueryRow(ctx, `SELECT coalesce(string_agg(machine_id,','),'') FROM paperboat.installation_machines WHERE 'console'=ANY(parts) AND 'console'<>ALL(standby)`).Scan(&got); err != nil || got != want {
			t.Fatalf("the console's name is with %q, want %q (%v)", got, want, err)
		}
	}
	server, other, third := newTestMachine(t), newTestMachine(t), newTestMachine(t)
	if joined, err := server.join(ctx, machines, line("", "server", "console", "admin", "storage", "tracker")); err != nil || joined.ClientAddressKey != "" {
		t.Fatalf("%+v %v", joined, err)
	}
	named(server.id)
	if err := server.pages(ctx, machines, PagesRequest{Leave: []string{"storage", "tracker"}}); err != nil {
		t.Fatalf("the storage and the tracker cannot be taken away: %v", err)
	}
	if err := server.pages(ctx, machines, PagesRequest{Serve: []string{"tracker"}}); !errors.Is(err, ErrMachine) {
		t.Fatalf("a part that is no page was served: %v", err)
	}

	early := line("operator_1", "console")
	used := line(CommandLine, "console", "watcher") // as from the admin panel: the page gets the key too
	joined, err := other.join(ctx, machines, used)
	if err != nil || joined.ClientAddressKey != installation.PageKey("the-key", other.id) || joined.ClientAddressKey == installation.PageKey("the-key", server.id) || !slices.Equal(joined.Parts, []string{"console", "watcher"}) {
		t.Fatalf("%+v %v", joined, err)
	}
	named(server.id)
	keys := func(want ...string) {
		t.Helper()
		if got, err := machines.PageKeys(ctx); err != nil || !slices.Equal(got, want) {
			t.Fatalf("%d keys count, want %d (%v)", len(got), len(want), err)
		}
	}
	keys(joined.ClientAddressKey)
	if err := other.pages(ctx, machines, PagesRequest{}); err != nil {
		t.Fatalf("a machine with a page may not ask for its settings: %v", err)
	}
	if _, _, err := machines.CreateCode(ctx, "operator_1", []string{"console"}); !errors.Is(err, ErrRunsElsewhere) {
		t.Fatalf("a line for a third console: %v", err)
	}
	if _, err := third.join(ctx, machines, early); !errors.Is(err, ErrRunsElsewhere) {
		t.Fatalf("a third console with a line made earlier: %v", err)
	}
	if err := other.pages(ctx, machines, PagesRequest{Serve: []string{"console"}}); !refused(err, "join_unreachable") {
		t.Fatalf("a machine nobody reaches: %v", err)
	}
	named(server.id)
	reachable = true
	for _, in := range []PagesRequest{{Serve: []string{"admin"}}, {Serve: []string{"server"}}, {Leave: []string{"server"}}, {Serve: []string{"console"}, Leave: []string{"console"}}} {
		if err := other.pages(ctx, machines, in); !errors.Is(err, ErrMachine) {
			t.Errorf("%+v: %v", in, err)
		}
	}
	if err := third.pages(ctx, machines, PagesRequest{Serve: []string{"console"}}); !errors.Is(err, installation.ErrSignature) {
		t.Fatalf("a stranger: %v", err)
	}
	for range 2 {
		if err := other.pages(ctx, machines, PagesRequest{Serve: []string{"console"}}); err != nil {
			t.Fatal(err)
		}
		named(other.id)
	}

	if err := server.pages(ctx, machines, PagesRequest{Leave: []string{"console"}}); err != nil {
		t.Fatal(err)
	}
	named(other.id)
	if joined, err = server.join(ctx, machines, line("", "console")); err != nil || !slices.Equal(joined.Parts, []string{"admin", "console", "server"}) {
		t.Fatalf("%+v %v", joined, err)
	}
	named(other.id)
	if err := server.pages(ctx, machines, PagesRequest{Serve: []string{"console"}}); err != nil {
		t.Fatal(err)
	}
	named(server.id)
	if err := other.pages(ctx, machines, PagesRequest{Serve: []string{"console"}}); err != nil { // the server's machine still runs it
		t.Fatal(err)
	}
	// A line used again does not bring back a page that was given away since: what is left of it, or nothing.
	if err := other.pages(ctx, machines, PagesRequest{Leave: []string{"console"}}); err != nil {
		t.Fatal(err)
	}
	keys()
	if joined, err = other.join(ctx, machines, used); err != nil || !slices.Equal(joined.Parts, []string{"watcher"}) || joined.ClientAddressKey != "" {
		t.Fatalf("the used line gave %+v %v", joined, err)
	}
	onlyAdmin := line("operator_1", "admin")
	if _, err := other.join(ctx, machines, onlyAdmin); err != nil {
		t.Fatal(err)
	}
	if err := other.pages(ctx, machines, PagesRequest{Leave: []string{"admin"}}); err != nil {
		t.Fatal(err)
	}
	if joined, err = other.join(ctx, machines, onlyAdmin); !refused(err, "join_used") {
		t.Fatalf("a line with nothing left gave %+v %v", joined, err)
	}
	if err := machines.Remove(ctx, "operator_1", other.id); err != nil {
		t.Fatal(err)
	}
}
