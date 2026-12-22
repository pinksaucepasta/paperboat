package daemoncmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/workspacepref"
)

func sharedMachinesServer(t *testing.T, byWorkspace map[string][]api.UserMachine) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/workspaces":
			_, _ = w.Write([]byte(`{"data":{"items":[{"id":"personal","name":"Personal","kind":"personal","role":"owner"},{"id":"team-a","name":"A","kind":"team","role":"member"},{"id":"team-b","name":"B","kind":"team","role":"member"}]}}`))
		case "/v1/machines":
			machines, ok := byWorkspace[r.URL.Query().Get("workspace")]
			if !ok {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":"workspace_unavailable","message":"not available"}}`))
				return
			}
			body, _ := json.Marshal(map[string]any{"data": map[string]any{"items": machines, "pagination": map[string]any{"limit": 200, "offset": 0, "total": len(machines), "next_offset": nil}}})
			_, _ = w.Write(body)
		default:
			t.Errorf("unexpected request %s", r.URL.RequestURI())
		}
	}))
}

func TestTeamSharedMachinesJoinTopologyOnlyWithPrivateAccess(t *testing.T) {
	own := api.UserMachine{ID: "machine_own", Alias: "own", Permissions: []string{"terminal"}}
	shared := api.UserMachine{ID: "machine_shared", Alias: "shared", AssignedIP: "127.100.1.9", Permissions: []string{"terminal", "private_access"}}
	terminalOnly := api.UserMachine{ID: "machine_terminal", Alias: "terminal-only", Permissions: []string{"terminal"}}
	server := sharedMachinesServer(t, map[string][]api.UserMachine{
		"team-a": {shared, terminalOnly, own},
		"team-b": {shared},
	})
	defer server.Close()
	scoped := func(workspace string) (*api.Client, error) {
		client := api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client())
		return client, client.SetWorkspace(workspace)
	}
	machines, err := (&teamSharedMachines{}).join(context.Background(), []api.UserMachine{own}, scoped, true)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, machine := range machines {
		ids = append(ids, machine.ID)
	}
	if len(ids) != 2 || ids[0] != "machine_own" || ids[1] != "machine_shared" {
		t.Fatalf("topology machines = %v, want the own machine and the one machine shared with private access, once", ids)
	}
}

func TestTeamSharedMachinesSkipAWorkspaceThatIsNoLongerAvailable(t *testing.T) {
	shared := api.UserMachine{ID: "machine_shared", Alias: "shared", Permissions: []string{"private_access"}}
	server := sharedMachinesServer(t, map[string][]api.UserMachine{"team-b": {shared}})
	defer server.Close()
	scoped := func(workspace string) (*api.Client, error) {
		client := api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client())
		return client, client.SetWorkspace(workspace)
	}
	machines, err := (&teamSharedMachines{}).join(context.Background(), nil, scoped, true)
	if err != nil || len(machines) != 1 || machines[0].ID != "machine_shared" {
		t.Fatalf("machines = %v, err = %v; the team that disappeared must not hide the other team's machine", machines, err)
	}
}

func TestFailedTeamLookupKeepsTheMachinesAlreadyOffered(t *testing.T) {
	shared := api.UserMachine{ID: "machine_shared", Alias: "shared", Permissions: []string{"private_access"}}
	healthy := sharedMachinesServer(t, map[string][]api.UserMachine{"team-a": {shared}, "team-b": {}})
	defer healthy.Close()
	cache := &teamSharedMachines{}
	scopedTo := func(server *httptest.Server) func(string) (*api.Client, error) {
		return func(workspace string) (*api.Client, error) {
			client := api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client())
			return client, client.SetWorkspace(workspace)
		}
	}
	if machines, err := cache.join(context.Background(), nil, scopedTo(healthy), true); err != nil || len(machines) != 1 {
		t.Fatalf("first lookup = %v, %v", machines, err)
	}
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer broken.Close()
	machines, err := cache.join(context.Background(), []api.UserMachine{{ID: "machine_own"}}, scopedTo(broken), true)
	if err == nil || len(machines) != 2 {
		t.Fatalf("machines = %v, err = %v; want the own and the already shared machine plus the failure", machines, err)
	}
	// Failing past the expiry: the team's machines leave, the own ones stay.
	cache.lastAt = time.Now().Add(-sharedMachinesMaxAge - time.Minute)
	machines, err = cache.join(context.Background(), []api.UserMachine{{ID: "machine_own"}}, scopedTo(broken), true)
	if err == nil || len(machines) != 1 || machines[0].ID != "machine_own" {
		t.Fatalf("machines = %v, err = %v; want only the own machine once the team answer expired", machines, err)
	}
}

// The daemon reads the workspace from the record pb switch writes (workspacepref) for the signed-in account; a
// record it cannot read is an error with personal, never a silent personal.
func TestActiveWorkspaceReadsWhatPbSwitchSaved(t *testing.T) {
	dir := t.TempDir()
	configPath, profileDir := filepath.Join(dir, "config.json"), filepath.Join(dir, "credentials")
	if err := os.WriteFile(configPath, []byte(`{"server_url":"https://api.example.test","auth":{"allow_file_fallback":true,"profile_dir":`+strconv.Quote(profileDir)+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	store := config.ProfileStore{Path: profileDir, Secrets: config.FileSecretStore{Dir: filepath.Join(profileDir, "secrets")}}
	expires := time.Now().Add(time.Hour)
	if err := store.Save(config.Profile{Issuer: cfg.ServerURL, Account: config.Account{ID: "account-1"}, CLIClientSessionID: "cls_test", AccessExpiresAt: expires},
		config.Credential{AccessToken: "token", RefreshToken: "refresh", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
	if selected, err := activeWorkspace(cfg, store); selected != personalWorkspace || err != nil {
		t.Fatalf("nothing saved = %q, %v; want personal", selected, err)
	}
	path, err := workspacepref.Path(cfg, cfg.ServerURL, "account-1", "active")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"workspace":"mobile-test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if selected, err := activeWorkspace(cfg, store); selected != "mobile-test" || err != nil {
		t.Fatalf("saved = %q, %v; want mobile-test", selected, err)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,`), 0o600); err != nil {
		t.Fatal(err)
	}
	if selected, err := activeWorkspace(cfg, store); selected != personalWorkspace || err == nil {
		t.Fatalf("unreadable = %q, %v; want personal with the error", selected, err)
	}
}

func TestTeamSharedSSHMachinesFollowTheManagedSSHGrant(t *testing.T) {
	ssh := &api.MachineSSH{OSUser: "ubuntu", Port: 22}
	granted := api.UserMachine{ID: "machine_t", Alias: "t", Permissions: []string{"exec", "managed_ssh"}, SSH: ssh}
	execOnly := api.UserMachine{ID: "machine_exec", Alias: "exec-only", Permissions: []string{"exec"}}
	byWorkspace := map[string][]api.UserMachine{"team-a": {granted, execOnly}, "team-b": {}}
	server := sharedMachinesServer(t, byWorkspace)
	defer server.Close()
	scoped := func(workspace string) (*api.Client, error) {
		client := api.New(server.URL, config.Credential{AccessToken: "session"}, server.Client())
		return client, client.SetWorkspace(workspace)
	}
	cache := &teamSharedMachines{}
	topology, err := cache.join(context.Background(), nil, scoped, true)
	if err != nil || len(topology) != 0 {
		t.Fatalf("topology = %v, err = %v; managed SSH alone must not enter the private-access topology", topology, err)
	}
	if got := cache.sshMachines(); len(got) != 1 || got[0].ID != "machine_t" {
		t.Fatalf("ssh machines = %v, want only the machine granted managed_ssh", got)
	}
	byWorkspace["team-a"] = []api.UserMachine{{ID: "machine_t", Alias: "t", Permissions: []string{"exec"}}}
	if _, err := cache.join(context.Background(), nil, scoped, true); err != nil {
		t.Fatal(err)
	}
	if got := cache.sshMachines(); len(got) != 0 {
		t.Fatalf("ssh machines = %v after the grant was removed, want none", got)
	}
}

// A machine a rule opens only as an exit node joins local access too, or choosing it would find no machine.
func TestExitNodeOnlyMachineJoinsLocalAccess(t *testing.T) {
	exit := api.UserMachine{ID: "machine_exit", Permissions: []string{exitNodePermission}, Reach: &api.MachineReach{ExitNode: true}}
	recordings := api.UserMachine{ID: "machine_recordings", Permissions: []string{}, Reach: &api.MachineReach{}}
	if got := mergeSharedMachines(nil, []api.UserMachine{exit, recordings}); len(got) != 1 || got[0].ID != exit.ID {
		t.Fatalf("local access: %+v", got)
	}
	if got := (api.MachineReach{Ports: "22,8000-8100", Services: []string{"nas"}, ExitNode: true}).String(); got != "ports 22,8000-8100, services nas, exit node" {
		t.Fatalf("reach %q", got)
	}
}
