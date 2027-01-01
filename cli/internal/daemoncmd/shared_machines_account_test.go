package daemoncmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// accountServer answers the team lookup: the workspaces, each one's machines and each one's Team Inbox requests (two
// for account_1 in team-a, one in personal, one for someone else), counting the inbox reads.
func accountServer(t *testing.T) (*httptest.Server, func() int) {
	t.Helper()
	var mu sync.Mutex
	inboxReads := 0
	machines := map[string][]api.UserMachine{"team-a": {{ID: "machine_team", Alias: "Team-Box", Permissions: []string{"terminal"}}}, "team-b": {}}
	requests := map[string][]map[string]string{
		"personal": {{"request_id": "r1", "recipient_account": "account_1", "status": "pending"}},
		"team-a":   {{"request_id": "r2", "recipient_account": "account_1", "status": "pending"}, {"request_id": "r3", "recipient_account": "account_1", "status": "pending"}, {"request_id": "r4", "recipient_account": "account_2", "status": "pending"}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		workspace := r.URL.Query().Get("workspace")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"data":{"id":"account_1","email":"dev@example.test","display_name":"Dev","hide_email":false}}`))
		case "/v1/workspaces":
			_, _ = w.Write([]byte(`{"data":{"items":[{"id":"personal","name":"Personal","kind":"personal","role":"owner"},{"id":"team-a","name":"A","kind":"team","role":"member"},{"id":"team-b","name":"B","kind":"team","role":"member"}]}}`))
		case "/v1/machines":
			body, _ := json.Marshal(map[string]any{"data": map[string]any{"items": machines[workspace], "pagination": map[string]any{"limit": 200, "offset": 0, "total": len(machines[workspace]), "next_offset": nil}}})
			_, _ = w.Write(body)
		case "/v1/team-inbox/requests":
			mu.Lock()
			inboxReads++
			mu.Unlock()
			waiting := append([]map[string]string{}, requests[workspace]...) // [] for none, as the server sends
			body, _ := json.Marshal(map[string]any{"data": map[string]any{"items": waiting, "pagination": map[string]any{"limit": 200, "offset": 0, "total": len(waiting), "next_offset": nil}}})
			_, _ = w.Write(body)
		default:
			t.Errorf("unexpected request %s", r.URL.RequestURI())
		}
	}))
	t.Cleanup(server.Close)
	return server, func() int { mu.Lock(); defer mu.Unlock(); return inboxReads }
}

var devAccount = config.Account{ID: "account_1", Email: "dev@example.test", DisplayName: "Dev"}

// The menu bar showed the address of an account that hides it. It is given only once the server says it may show.
func TestAccountEmailIsGivenOnlyOnceItIsKnownToShow(t *testing.T) {
	var hide, fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/me" || fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `{"data":{"id":"account_1","email":"dev@example.test","display_name":"Dev","hide_email":%t}}`, hide.Load())
	}))
	t.Cleanup(server.Close)
	lookup := &teamSharedMachines{workspaces: []clientapi.Workspace{}}
	check := func(step string, signedIn config.Account, email, name string) {
		t.Helper()
		account, err := lookup.account(t.Context(), signedIn, "", true, func(string) (*api.Client, error) {
			return api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client()), nil
		})
		if err != nil || account.Email != email || account.DisplayName != name {
			t.Fatalf("%s: %+v %v", step, account, err)
		}
	}
	fail.Store(true)
	check("never read", devAccount, "", "Dev")
	check("never read, the name is an address", config.Account{ID: "account_1", DisplayName: "dev@example.test"}, "", "")
	fail.Store(false)
	check("shown", devAccount, "dev@example.test", "Dev")
	fail.Store(true)
	check("a failed read keeps it", devAccount, "dev@example.test", "Dev")
	fail.Store(false)
	hide.Store(true)
	check("hidden", devAccount, "", "Dev")
	check("another account", config.Account{ID: "account_2", Email: "two@example.test"}, "", "")
}

// The menu bar app's account comes from the lookup the daemon already makes for team machines: every workspace by
// name, its machines under their names there (personal: the account's own); the only added reads are each
// workspace's waiting Team Inbox requests, and the lookup itself reads no Team Inbox.
func TestTeamLookupGivesTheMenuBarAppItsAccount(t *testing.T) {
	server, inboxReads := accountServer(t)
	scoped := func(workspace string) (*api.Client, error) {
		client := api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client())
		return client, client.SetWorkspace(workspace)
	}
	lookup := &teamSharedMachines{}
	if account, err := lookup.account(context.Background(), devAccount, "https://console.example.test", true, scoped); account != nil || err != nil || inboxReads() != 0 {
		t.Fatalf("before any lookup answered: %+v %v (%d inbox reads)", account, err, inboxReads())
	}
	own := []api.UserMachine{{ID: "machine_own", Alias: "laptop"}}
	if _, err := lookup.join(context.Background(), own, scoped, true); err != nil {
		t.Fatal(err)
	}
	if inboxReads() != 0 {
		t.Fatalf("the team lookup read the Team Inbox %d times", inboxReads())
	}
	account, err := lookup.account(context.Background(), devAccount, "https://console.example.test", true, scoped)
	if err != nil || account == nil || account.Email != "dev@example.test" || account.ConsoleURL != "https://console.example.test" || len(account.Workspaces) != 3 {
		t.Fatalf("account %+v: %v", account, err)
	}
	personal, teamA, teamB := account.Workspaces[0], account.Workspaces[1], account.Workspaces[2]
	if personal.ID != "personal" || personal.Name != "Personal" || personal.Machines["machine_own"] != "laptop" || len(personal.Machines) != 1 || personal.Inbox != 1 {
		t.Errorf("personal %+v", personal)
	}
	if teamA.ID != "team-a" || teamA.Name != "A" || teamA.Kind != "team" || teamA.Machines["machine_team"] != "Team-Box" || teamA.Inbox != 2 {
		t.Errorf("team-a %+v (someone else's request is not this account's)", teamA)
	}
	if teamB.ID != "team-b" || len(teamB.Machines) != 0 || teamB.Inbox != 0 {
		t.Errorf("team-b %+v", teamB)
	}
}

// Signed in with a scoped API token the server refuses the Team Inbox: the menu bar app still gets its workspaces and machines.
func TestAccountWithoutAnInboxForAScopedToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"outside_token_scope","message":"This API token's scope does not cover this request."}}`))
	}))
	t.Cleanup(server.Close)
	lookup := &teamSharedMachines{own: []api.UserMachine{{ID: "machine_own", Alias: "laptop"}}, workspaces: []clientapi.Workspace{{ID: "personal", Name: "Personal", Kind: "personal"}}}
	account, err := lookup.account(t.Context(), devAccount, "", true, func(workspace string) (*api.Client, error) {
		client := api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client())
		return client, client.SetWorkspace(workspace)
	})
	if err != nil || account == nil || account.Workspaces[0].Machines["machine_own"] != "laptop" || account.Workspaces[0].Inbox != 0 {
		t.Fatalf("account %+v: %v", account, err)
	}
}

// A team whose company sign-in is due is marked and asked for nothing, and the other teams keep working.
func TestATeamWhoseSignInIsDueDoesNotHoldUpTheOthers(t *testing.T) {
	due := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/workspaces":
			_, _ = fmt.Fprintf(w, `{"data":{"items":[{"id":"personal","name":"Personal","kind":"personal","role":"owner"},{"id":"team-a","name":"A","kind":"team","role":"member","sso_required":true,"sso_signed_in":%t,"sso_signed_in_until":"2026-12-31T12:00:00Z"},{"id":"team-b","name":"B","kind":"team","role":"member"}]}}`, !due)
		case due && r.URL.Query().Get("workspace") == "team-a":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"team_sso_required","message":"sign in"}}`))
		case r.URL.Path == "/v1/machines":
			_, _ = fmt.Fprintf(w, `{"data":{"items":[{"id":"machine_%[1]s","alias":"box"}],"pagination":{"limit":200,"offset":0,"total":1,"next_offset":null}}}`, r.URL.Query().Get("workspace"))
		default:
			_, _ = w.Write([]byte(`{"data":{"items":[],"pagination":{"limit":200,"offset":0,"total":0,"next_offset":null}}}`))
		}
	}))
	t.Cleanup(server.Close)
	scoped := func(workspace string) (*api.Client, error) {
		client := api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client())
		return client, client.SetWorkspace(workspace)
	}
	lookup := &teamSharedMachines{}
	for _, due = range []bool{true, false, true} { // a pass that asks for no workspaces still sees the change
		if _, err := lookup.join(t.Context(), nil, scoped, false); err != nil {
			t.Fatal(err)
		}
		account, err := lookup.account(t.Context(), devAccount, "", true, scoped)
		if err != nil || len(account.Workspaces) != 3 {
			t.Fatalf("due %t: account %+v: %v", due, account, err)
		}
		if a, b := account.Workspaces[1], account.Workspaces[2]; a.NeedsSignIn != due || a.SignedInUntil == nil || b.SignedInUntil != nil || (len(a.Machines) == 0) != due || b.NeedsSignIn || len(b.Machines) != 1 {
			t.Fatalf("due %t: team-a %+v, team-b %+v", due, a, b)
		}
		if lookup.answers("team-a") == due || !lookup.answers("team-b") {
			t.Fatalf("due %t: a switch into team-a must read it again only after the sign-in", due)
		}
	}
}

// The sign-in can run out between the list of workspaces and the reads of the team.
func TestASignInThatRunsOutDuringThePassFailsNothing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/workspaces" {
			_, _ = w.Write([]byte(`{"data":{"items":[{"id":"personal","name":"Personal","kind":"personal","role":"owner"},{"id":"team-a","name":"A","kind":"team","role":"member","sso_required":true,"sso_signed_in":true}]}}`))
			return
		}
		if r.URL.Query().Get("workspace") != "team-a" {
			_, _ = w.Write([]byte(`{"data":{"items":[],"pagination":{"limit":200,"offset":0,"total":0,"next_offset":null}}}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"team_sso_required","message":"sign in"}}`))
	}))
	t.Cleanup(server.Close)
	scoped := func(workspace string) (*api.Client, error) {
		client := api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client())
		return client, client.SetWorkspace(workspace)
	}
	lookup := &teamSharedMachines{}
	if _, err := lookup.join(t.Context(), nil, scoped, true); err != nil {
		t.Fatal(err)
	}
	if lookup.answers("team-a") { // a computer without the menu bar app reads no Inbox
		t.Fatal("a switch into the team after the sign-in would not read its machines")
	}
	signedIn := true // it runs out after the pass: the Inbox read is the first to hear it
	lookup.workspaces[1].SSOSignedIn = &signedIn
	lookup.last = map[string][]api.UserMachine{"team-a": {{ID: "machine_a", Alias: "box", Permissions: []string{managedSSHPermission}}}}
	_, before := lookup.held()
	if account, err := lookup.account(t.Context(), devAccount, "", true, scoped); err != nil || len(account.Workspaces) != 2 || !account.Workspaces[1].NeedsSignIn || len(account.Workspaces[1].Machines) != 0 || account.Workspaces[0].NeedsSignIn {
		t.Fatalf("account %+v: %v", account, err)
	}
	if _, after := lookup.held(); len(after["team-a"]) != 0 || len(lookup.sshMachines()) != 0 || len(before["team-a"]) != 1 {
		t.Fatalf("the team's machines stay listed: %+v, or were taken from who reads them: %+v", after, before)
	}
	if account, err := lookup.account(t.Context(), devAccount, "", false, scoped); err != nil || !account.Workspaces[1].NeedsSignIn || lookup.answers("team-a") {
		t.Fatalf("the mark is lost with the next pass: %+v: %v", account, err)
	}
}

// A pass no Team Inbox topic asked for keeps the counts, and asks only for a workspace never counted.
func TestInboxCountsAreReadOnlyWhenTheyCanHaveChanged(t *testing.T) {
	server, inboxReads := accountServer(t)
	scoped := func(workspace string) (*api.Client, error) {
		client := api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client())
		return client, client.SetWorkspace(workspace)
	}
	lookup := &teamSharedMachines{}
	if _, err := lookup.join(t.Context(), nil, scoped, true); err != nil {
		t.Fatal(err)
	}
	for step, want := range []struct {
		readInbox bool
		reads     int
	}{{false, 3}, {false, 3}, {true, 6}} {
		account, err := lookup.account(t.Context(), devAccount, "", want.readInbox, scoped)
		if err != nil || account.Workspaces[1].Inbox != 2 || inboxReads() != want.reads {
			t.Fatalf("step %d: account %+v err=%v reads=%d, want %d", step, account, err, inboxReads(), want.reads)
		}
	}
	delete(lookup.inbox, "team-b") // a team joined since
	if _, err := lookup.account(t.Context(), devAccount, "", false, scoped); err != nil || inboxReads() != 7 {
		t.Fatalf("err=%v reads=%d, want one for the new team", err, inboxReads())
	}
}
