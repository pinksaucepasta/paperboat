package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// serverRequest is one request the test server got; end is zero while it is unanswered.
type serverRequest struct {
	name       string
	start, end time.Time
}

// countedServer answers a command's requests after a fixed delay and records them, so requests made one after the
// other are told from those made together.
type countedServer struct {
	*httptest.Server
	rounds   []int
	mu       sync.Mutex
	requests []serverRequest
}

const (
	countedAnswerDelay = 30 * time.Millisecond
	countedRoundWait   = 3 * time.Second
)

// newCountedServer takes the sizes of the rounds the command should ask in, where a round is more than one request.
func newCountedServer(t *testing.T, rounds []int, answer map[string]http.HandlerFunc) *countedServer {
	t.Helper()
	s := &countedServer{rounds: rounds}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		index := len(s.requests)
		s.requests = append(s.requests, serverRequest{name: r.Method + " " + r.URL.Path, start: time.Now()})
		s.mu.Unlock()
		s.awaitRound(index)
		time.Sleep(countedAnswerDelay)
		// Taken before the answer is written: the command's next request starts after it.
		s.mu.Lock()
		s.requests[index].end = time.Now()
		s.mu.Unlock()
		if handle, ok := answer[r.Method+" "+r.URL.Path]; ok {
			handle(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// awaitRound holds a request until its whole round has arrived, so requests made together count as together however late
// a busy machine starts one (#171). One that comes only after an answer never arrives in time: it counts as in a row.
func (s *countedServer) awaitRound(index int) {
	arrived := 0
	for _, size := range s.rounds {
		if arrived += size; index < arrived {
			break
		}
	}
	for until := time.Now().Add(countedRoundWait); time.Now().Before(until); time.Sleep(time.Millisecond) {
		s.mu.Lock()
		complete := len(s.requests) >= arrived
		s.mu.Unlock()
		if complete {
			return
		}
	}
}

// before is the names, in order, of the requests answered before at, and how many of them were made in a row: each
// after the one before it was answered.
func (s *countedServer) before(at time.Time) (names []string, inRow int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var kept []serverRequest
	depth := map[int]int{}
	for _, request := range s.requests {
		if request.end.IsZero() || request.end.After(at) {
			continue
		}
		index := len(kept)
		depth[index] = 1
		for earlier, previous := range kept {
			if !previous.end.After(request.start) {
				depth[index] = max(depth[index], depth[earlier]+1)
			}
		}
		inRow = max(inRow, depth[index])
		kept, names = append(kept, request), append(names, request.name)
	}
	return names, inRow
}

// settled is every request made, once none has come for a while.
func (s *countedServer) settled() (all []string) {
	for quiet := 0; quiet < 6; quiet++ {
		time.Sleep(countedAnswerDelay)
		s.mu.Lock()
		if len(s.requests) != len(all) {
			all, quiet = nil, 0
			for _, request := range s.requests {
				all = append(all, request.name)
			}
		}
		s.mu.Unlock()
	}
	return all
}

// runCounted runs one pb command of a signed-in person (account_me) whose running daemon holds machines and relays the
// command's requests to a test server.
func runCounted(t *testing.T, machines []localapi.MachineStatus, answer map[string]http.HandlerFunc, args ...string) (names []string, inRow int, err error) {
	t.Helper()
	names, inRow, _, err = runCountedToTheEnd(t, machines, nil, answer, args...)
	return names, inRow, err
}

// runCountedToTheEnd is runCounted that also names every request made because of the command, those after it too, and
// takes the rounds it should ask in (newCountedServer).
func runCountedToTheEnd(t *testing.T, machines []localapi.MachineStatus, rounds []int, answer map[string]http.HandlerFunc, args ...string) (names []string, inRow int, all []string, err error) {
	t.Helper()
	backend := newCountedServer(t, rounds, answer)
	configPath, hostCtx, stop := serveKnownMachines(t, machines, backend.URL, nil)
	defer stop()
	command := newRootCommand()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs(append([]string{"--config", configPath, "--no-customization"}, args...))
	commandCtx, finish := context.WithTimeout(withMachineBlip(hostCtx, 400*time.Millisecond, 50*time.Millisecond), 10*time.Second)
	defer finish()
	commandErr := command.ExecuteContext(commandCtx)
	names, inRow = backend.before(time.Now())
	return names, inRow, backend.settled(), commandErr
}

// serveKnownMachines is the running daemon of a signed-in person (account_me): it holds machines, relays requests to
// backendURL and hands files to transfers. hostCtx is the context a command finds it with.
func serveKnownMachines(t *testing.T, machines []localapi.MachineStatus, backendURL string, transfers localapi.FileTransferBroker) (configPath string, hostCtx context.Context, stop func()) {
	t.Helper()
	_, configPath = localDaemonReadinessTestConfig(t, true)
	t.Setenv("PAPERBOAT_TERMINAL_SESSION_ID", "")
	writeTestProfileOf(t, filepath.Dir(configPath), configPath, backendURL, config.Account{ID: "account_me"})
	prepareTestRegistration(t, backendURL)
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	snapshots, err := localapi.NewSnapshotStore(&localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: 1, ObservedAt: time.Now().UTC(), DaemonState: "ready", DaemonVersion: "dev", Machines: machines})
	if err != nil {
		t.Fatal(err)
	}
	serverConfig, err := commandLocalAPIServerConfig(paths.SocketPath, snapshots)
	if err != nil {
		t.Fatal(err)
	}
	if serverConfig.ServerRelay, err = localapi.NewServerRelay(backendURL, http.DefaultTransport); err != nil {
		t.Fatal(err)
	}
	serverConfig.FileTransfers = transfers
	server, err := localapi.NewServer(serverConfig)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForCommandSocket(t, paths.SocketPath)
	paths.StateRoot = t.TempDir() // a running service has its state folder; on Windows the tests' own does not exist
	hostCtx = withHostDependencies(context.Background(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return paths, nil }
	})
	return configPath, hostCtx, func() { stopLocalDaemonReadinessServer(t, cancel, done) }
}

func countedMachine(owner string) localapi.MachineStatus {
	return localapi.MachineStatus{ID: "machine_destination", EnvironmentID: "environment_destination", Alias: "destination", Ownership: "personal", OwnerAccount: owner, Platform: "linux", Eligible: true, RuntimeState: "ready", Generation: 1, SelectedPath: "none", StandbyPath: "none", TransferReadiness: "ready", LeaseReadiness: "ready", SSHReadiness: "ready",
		NATMappingIPv4: "unknown", NATMappingIPv6: "unknown", CaptivePortal: "unknown", PMTU: "unknown", RouterProtocol: "unknown", RouterMapping: "unknown", MappingLifetime: "unknown", UpdateHealth: "unknown"}
}

// sendToKnownMachine runs pb send to a machine of owner's that the daemon holds.
func sendToKnownMachine(t *testing.T, owner string, answer map[string]http.HandlerFunc) ([]string, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "known.bin")
	if err := os.WriteFile(file, []byte("known"), 0o600); err != nil {
		t.Fatal(err)
	}
	names, _, err := runCounted(t, []localapi.MachineStatus{countedMachine(owner)}, answer, "send", file, "--to", "destination")
	return names, err
}

// A send to one's own machine asked the server nine things in a row before the prompt came back (2.5 s for 1 MB at
// 0.18 s away). The daemon knows the machine and whose it is, so the one question left is whether the send is allowed.
func TestSendToOwnMachineAsksTheServerOnce(t *testing.T) {
	released := make(chan struct{})
	reached, err := sendToKnownMachine(t, "account_me", map[string]http.HandlerFunc{
		"POST /v1/sends/prepare": func(w http.ResponseWriter, _ *http.Request) {
			// No endpoint: the send ends before any peer work.
			writeAPIData(t, w, api.SendPrepareResponse{Request: api.TeamInboxRequest{RequestID: "request_own", Status: "not_required"}, FileTransferMode: "automatic", Descriptor: &api.FileTransfer{DestinationMachineID: "machine_destination", Auth: api.AuthMaterial{Method: "bearer", Token: "t", AccessSessionID: "session_own"}}})
		},
		// The release is not waited for: it is answered only when the command has ended.
		"POST /v1/file-transfer-sessions/release": func(w http.ResponseWriter, _ *http.Request) { <-released; w.WriteHeader(http.StatusNoContent) },
	})
	close(released)
	if err == nil || err.Error() != "server returned an invalid file transfer descriptor" {
		t.Fatalf("err=%v, want the descriptor validation", err)
	}
	reached = slices.DeleteFunc(reached, func(request string) bool { return request == "POST /v1/file-transfer-sessions/release" })
	if !slices.Equal(reached, []string{"POST /v1/sends/prepare"}) {
		t.Fatalf("a send to one's own machine asked %q, want the prepare call only", reached)
	}
}

// The daemon's view may be old. A machine that changed hands is asked about again, as for a teammate's.
func TestSendToAMachineThatChangedHandsAsksItsMode(t *testing.T) {
	reached, err := sendToKnownMachine(t, "account_me", map[string]http.HandlerFunc{
		"POST /v1/sends/prepare": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"send_mode_changed","message":"changed"}}`))
		},
		"GET /v1/team-inbox/send-mode": func(w http.ResponseWriter, _ *http.Request) { writeAPIData(t, w, map[string]bool{"own": true}) },
	})
	if err == nil || len(reached) < 3 || !slices.Equal(reached[:3], []string{"POST /v1/sends/prepare", "GET /v1/team-inbox/send-mode", "POST /v1/sends/prepare"}) {
		t.Fatalf("requests=%q err=%v", reached, err)
	}
}

// A refusal of a machine the daemon still lists says what the server knows about it now.
func TestSendToAKnownMachineWhosePolicyTurnedFilesOffSaysSo(t *testing.T) {
	_, err := sendToKnownMachine(t, "account_me", map[string]http.HandlerFunc{
		"POST /v1/sends/prepare": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"user_machine_not_found","message":"Source or destination machine was not found."}}`))
		},
		"GET /v1/machines/machine_destination": func(w http.ResponseWriter, _ *http.Request) {
			writeAPIData(t, w, api.UserMachine{ID: "machine_destination", EnvironmentID: "environment_destination", Alias: "destination", State: "revoked", InstallationGeneration: 1})
		},
	})
	if err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("err=%v, want the machine named revoked", err)
	}
}

// A send to a machine that has been off for hours asked the server about it some forty times over 15 s before it said
// so. One that went silent a moment ago may be restarting: it is still waited for.
func TestSendToAnOfflineMachineAnswersAtOnce(t *testing.T) {
	offline := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"machine_offline","message":"offline"}}`))
	}
	for name, test := range map[string]struct {
		silent time.Duration
		once   bool
	}{"for hours": {3 * time.Hour, true}, "a moment": {5 * time.Second, false}} {
		t.Run(name, func(t *testing.T) {
			seen := time.Now().Add(-test.silent)
			known := countedMachine("account_me")
			known.RuntimeState = "offline"
			file := filepath.Join(t.TempDir(), "offline.bin")
			if err := os.WriteFile(file, []byte("offline"), 0o600); err != nil {
				t.Fatal(err)
			}
			names, inRow, err := runCounted(t, []localapi.MachineStatus{known}, map[string]http.HandlerFunc{
				"GET /v1/machines": func(w http.ResponseWriter, _ *http.Request) {
					writeAPIData(t, w, map[string]any{"items": []api.UserMachine{{ID: "machine_destination", EnvironmentID: "environment_destination", Alias: "destination", Ownership: "personal", OwnerAccount: "account_me", State: "offline", LastSeenAt: &seen, Platform: "linux", InstallationGeneration: 1, Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true}}}}, "pagination": api.Pagination{Limit: 200, Total: 1}})
				},
				"POST /v1/sends/prepare": offline,
			}, "send", file, "--to", "destination")
			if !machineOfflineError(err) {
				t.Fatalf("err=%v, want the machine named offline", err)
			}
			if once := inRow == 2; once != test.once {
				t.Fatalf("%d requests in a row (%q), asked once: %t, want %t", inRow, names, once, test.once)
			}
		})
	}
}

// A teammate's machine is found in two round trips, however many teams the person is in: the own machines and the
// list of teams together, then every team's machines together.
func TestATeammatesMachineIsFoundInTwoRoundTrips(t *testing.T) {
	file := filepath.Join(t.TempDir(), "teammate.bin")
	if err := os.WriteFile(file, []byte("teammate"), 0o600); err != nil {
		t.Fatal(err)
	}
	laptop := countedMachine("account_me")
	laptop.ID, laptop.EnvironmentID, laptop.Alias = "machine_laptop", "environment_laptop", "laptop"
	names, inRow, _, err := runCountedToTheEnd(t, []localapi.MachineStatus{laptop}, []int{2, 3}, map[string]http.HandlerFunc{
		"GET /v1/workspaces": func(w http.ResponseWriter, _ *http.Request) {
			writeTestWorkspaces(t, w, "personal", "team-a", "team-b", "team-c")
		},
		"GET /v1/machines": func(w http.ResponseWriter, r *http.Request) {
			items := []api.UserMachine{}
			if r.URL.Query().Get("workspace") == "team-b" {
				items = append(items, api.UserMachine{ID: "machine_destination", EnvironmentID: "environment_destination", Alias: "destination", Ownership: "personal", OwnerAccount: "account_teammate", State: "online", Online: true, Platform: "linux", InstallationGeneration: 1, Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true}}})
			}
			writeAPIData(t, w, map[string]any{"items": items, "pagination": api.Pagination{Limit: 200, Total: len(items)}})
		},
	}, "send", file, "--to", "destination")
	// Then how the machine takes a send (its list is sealed for its owner), which this server does not answer.
	if err == nil || inRow != 3 || len(names) != 6 || names[5] != "GET /v1/team-inbox/send-mode" {
		t.Fatalf("%d in a row (%q), err=%v, want the machine found in 2 and asked how it takes a send", inRow, names, err)
	}
}

// The saved destination belongs to the account: a send to it names the machine's own workspace, not the selected one.
func TestSendToTheSavedDestinationNamesItsWorkspace(t *testing.T) {
	for name, test := range map[string]struct{ selected, team, want string }{
		"own machine, a team selected":    {"team-a", "", "personal"},
		"team machine, personal selected": {"personal", "team-a", "team-a"},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "saved.bin")
			if err := os.WriteFile(file, []byte("saved"), 0o600); err != nil {
				t.Fatal(err)
			}
			asked := make(chan string, 8)
			names, _, err := runCounted(t, nil, map[string]http.HandlerFunc{
				"GET /v1/workspaces": func(w http.ResponseWriter, _ *http.Request) {
					writeTestWorkspaces(t, w, "personal", "team-a")
				},
				"GET /v1/transfer-destination-default": func(w http.ResponseWriter, _ *http.Request) {
					writeAPIData(t, w, api.TransferDestinationDefault{Configured: true, Machine: &api.UserMachine{ID: "machine_destination", EnvironmentID: "environment_destination", Alias: "destination", OwnerAccount: "account_me", OwnerTeamID: test.team, State: "online", Online: true, Platform: "linux", InstallationGeneration: 1, Capabilities: api.MachineCapabilities{FileReceive: api.MachineCapability{Configured: true}}}})
				},
				"POST /v1/sends/prepare": func(w http.ResponseWriter, r *http.Request) {
					asked <- r.URL.Query().Get("workspace")
					http.NotFound(w, r)
				},
			}, "--workspace", test.selected, "send", file)
			select {
			case got := <-asked:
				if got != test.want {
					t.Fatalf("prepared in workspace %q, want %q", got, test.want)
				}
			default:
				t.Fatalf("no prepare call: requests=%q err=%v", names, err)
			}
		})
	}
}
