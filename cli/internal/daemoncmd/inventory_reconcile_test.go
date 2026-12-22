package daemoncmd

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/testcert"
)

type countedRequest struct {
	path       string
	start, end time.Time
}

// inventoryServer answers an inventory pass's reads after a fixed delay and records them.
type inventoryServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []countedRequest
}

func newInventoryServer(t *testing.T, byWorkspace map[string][]api.UserMachine, services []api.MachineServicesMachine) *inventoryServer {
	t.Helper()
	s := &inventoryServer{}
	page := map[string]any{"limit": 200, "offset": 0, "total": 0, "next_offset": nil}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		index := len(s.requests)
		s.requests = append(s.requests, countedRequest{path: r.URL.Path, start: time.Now()})
		s.mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		s.mu.Lock()
		s.requests[index].end = time.Now()
		s.mu.Unlock()
		var data any
		switch r.URL.Path {
		case "/v1/machines":
			machines := byWorkspace[r.URL.Query().Get("workspace")]
			data = map[string]any{"items": machines, "pagination": map[string]any{"limit": 200, "offset": 0, "total": len(machines), "next_offset": nil}}
		case "/v1/workspaces":
			data = map[string]any{"items": []map[string]string{{"id": "personal", "name": "Personal", "kind": "personal", "role": "owner"}, {"id": "team-a", "name": "A", "kind": "team", "role": "member"}}}
		case "/v1/machine-services":
			data = map[string]any{"items": services}
		case "/v1/previews":
			data = map[string]any{"items": []any{}, "next_cursor": ""}
		case "/v1/terminal-sessions":
			data = map[string]any{"sessions": []any{}, "pagination": page}
		default:
			t.Errorf("unexpected request %s", r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(s.Close)
	return s
}

// counts is the requests so far by path, and how many were made in a row: each after the one before it was answered.
func (s *inventoryServer) counts() (byPath map[string]int, total, inRow int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	byPath = map[string]int{}
	depth := make([]int, len(s.requests))
	for index, request := range s.requests {
		byPath[request.path]++
		depth[index] = 1
		for earlier, previous := range s.requests[:index] {
			if !previous.end.IsZero() && !previous.end.After(request.start) {
				depth[index] = max(depth[index], depth[earlier]+1)
			}
		}
		inRow = max(inRow, depth[index])
	}
	return byPath, len(s.requests), inRow
}

type sessionAuth struct{}

func (sessionAuth) Credential() (config.Credential, error) {
	return config.Credential{AccessToken: "session"}, nil
}

func inventoryMachine(id, alias, ip string) (api.UserMachine, api.MachineServicesMachine) {
	return api.UserMachine{ID: id, Alias: alias, AssignedIP: ip, NetworkApproved: true, Online: true, State: "online", Permissions: []string{privateAccessPermission}},
		api.MachineServicesMachine{MachineID: id, ExpiresAt: time.Now().Add(time.Hour), Services: []api.MachineServicePort{{Port: 8080}}}
}

func startedCoordinator(t *testing.T) *Coordinator {
	t.Helper()
	ca, err := testcert.New()
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewCoordinator(CoordinatorConfig{NameClient: &coordinatorNameClient{},
		DialMachine:      func(context.Context, string, int) (net.Conn, error) { return nil, net.ErrClosed },
		IssueCertificate: func(_ context.Context, name, _ string, _ int) (tls.Certificate, error) { return ca.TLS(name) }})
	if err != nil {
		t.Fatal(err)
	}
	c.ctx, c.cancel = context.WithCancel(t.Context())
	t.Cleanup(func() { _ = c.Stop() })
	return c
}

// The start after a sign-in read the server 28 times in a row, and pb switch waited for six reads in a row. The start
// takes two passes of three (machines; what they need, together; each team's machines), and the switch none.
func TestServiceStartAndSwitchRequestsInARow(t *testing.T) {
	own, ownServices := inventoryMachine("machine_own", "studio", "127.100.1.7")
	team, teamServices := inventoryMachine("machine_team", "studio", "127.100.1.8")
	server := newInventoryServer(t, map[string][]api.UserMachine{"": {own}, "team-a": {team}}, []api.MachineServicesMachine{ownServices, teamServices})
	c := startedCoordinator(t)
	var selected atomic.Pointer[string]
	choose := func(workspace string) { selected.Store(&workspace) }
	choose(personalWorkspace)
	r := &inventoryReconciler{
		credential: func(context.Context) (config.Credential, error) { return sessionAuth{}.Credential() },
		client: func(credential config.Credential) *api.Client {
			return api.New(server.URL, credential, server.Client())
		},
		teams: &teamSharedMachines{}, coordinator: c,
		workspace: func() (string, error) { return *selected.Load(), nil },
	}
	if r.applyWorkspace(t.Context()) {
		t.Fatal("a workspace was applied before any machine was read")
	}
	store, err := localapi.NewSnapshotStore(nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := machineevents.NewPushed()
	first := true
	asked := make(chan error, 1)
	var inventory *localdaemon.Inventory
	inventory, err = localdaemon.NewInventory(localdaemon.InventoryConfig{
		Source: localdaemon.AuthenticatedMachineSource{ServerURL: server.URL, Auth: sessionAuth{}, HTTPClient: server.Client()},
		Store:  store, RefreshInterval: time.Hour, ReconcileMachines: r.reconcile, ApplyWorkspace: r.applyWorkspace,
		Events: hub.Subscribe(machineevents.TopicInventory), AccessEvents: hub.Subscribe(machineevents.TopicMachineAccess), Nudge: c.LocalAccessChanged(),
		OnMachines: func(context.Context, []api.UserMachine) {
			if !first {
				return
			}
			first = false
			inventory.RequestRefresh() // managed SSH started
			hub.Push(nil, true)        // the change stream's first answer
			go func() { asked <- inventory.Refresh(t.Context()) }()
			time.Sleep(200 * time.Millisecond)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inventory.Run(ctx) }()
	defer func() { cancel(); <-done }()
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond) // past every debounce
	byPath, before, inRow := server.counts()
	if byPath["/v1/workspaces"] != 2 || byPath["/v1/machine-services"] != 2 || inRow != 6 {
		t.Fatalf("requests %v, %d in a row; want two passes, 6 in a row", byPath, inRow)
	}
	if got, err := c.rpcBackend.ResolveMachine(t.Context(), "studio"); err != nil || got.GetMachineId() != "machine_own" {
		t.Fatalf("personal studio = %v, %v", got, err)
	}

	choose("team-a")
	if err := inventory.WorkspaceChanged(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, after, _ := server.counts()
	if got, err := c.rpcBackend.ResolveMachine(t.Context(), "studio"); err != nil || got.GetMachineId() != "machine_team" {
		t.Fatalf("studio right after the switch = %v, %v; want the team's machine", got, err)
	}
	// The pass that follows may already have sent its first read.
	if after > before+1 {
		t.Fatalf("the switch waited for %d requests, want none", after-before)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if byPath, _, _ := server.counts(); byPath["/v1/workspaces"] == 3 {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the server was not read again after the switch: %v", byPath)
		}
	}

	// A team the last lookup did not list: nothing held can answer, so the switch waits for the server.
	choose("team-new")
	if r.applyWorkspace(t.Context()) {
		t.Fatal("an unknown workspace was applied from the held copy")
	}
}

// A switch between two reads keeps the ports the last read listed, though its lease has ended since, and a service list
// that arrives after the switch keeps the new names.
func TestNamesAppliedFromTheHeldCopyKeepPortsAndStay(t *testing.T) {
	c := startedCoordinator(t)
	own, ownServices := inventoryMachine("machine_own", "studio", "127.100.1.7")
	team, teamServices := inventoryMachine("machine_team", "studio", "127.100.1.8")
	teamServices.ExpiresAt = time.Now().Add(300 * time.Millisecond)
	names := func(id string) daemonrpc.MachineNames {
		return daemonrpc.NameMachines([]daemonrpc.NamedMachine{{ID: id, Alias: "studio"}})
	}
	if err := c.ApplyNamedMachines(t.Context(), []api.UserMachine{own, team}, []api.MachineServicesMachine{ownServices, teamServices}, names("machine_own")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	expect := func(step string) {
		t.Helper()
		if got, err := c.rpcBackend.ResolveMachine(t.Context(), "studio"); err != nil || got.GetMachineId() != "machine_team" || len(got.GetForwardedPorts()) != 1 {
			t.Fatalf("%s: studio = %v, %v; want the team's machine with its port", step, got, err)
		}
	}
	if applied, err := c.ApplyNames(t.Context(), names("machine_team")); err != nil || !applied {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	expect("after the switch")
	teamServices.ExpiresAt = time.Now().Add(time.Hour)
	if err := c.ApplyServices(t.Context(), []api.MachineServicesMachine{ownServices, teamServices}); err != nil {
		t.Fatal(err)
	}
	expect("after a service list")
}

// An unreadable saved workspace is reported by the pass, as before.
func TestReconcileReportsAnUnreadableWorkspace(t *testing.T) {
	r := &inventoryReconciler{coordinator: startedCoordinator(t), teams: &teamSharedMachines{}, workspace: func() (string, error) { return personalWorkspace, errors.New("unreadable") }}
	var pending localdaemon.LocalAccessPendingError
	if err := r.apply(func(string) error { return nil }); !errors.As(err, &pending) || pending.Step != "workspace_preference" {
		t.Fatalf("err=%v, want the workspace_preference step", err)
	}
}
