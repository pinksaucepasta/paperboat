package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

type execRecoveryBroker func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (net.Conn, error)

func (f execRecoveryBroker) OpenPeerStream(ctx context.Context, p localapi.Peer, r localapi.PeerStreamRequest) (net.Conn, error) {
	return f(ctx, p, r)
}

type execRecoveryHandshakeEOF struct{}

func (execRecoveryHandshakeEOF) Error() string            { return "fixture handshake lost" }
func (execRecoveryHandshakeEOF) Unwrap() error            { return io.EOF }
func (execRecoveryHandshakeEOF) TransportRetryable() bool { return true }

type execRecoveryRemote struct {
	execInputTestConn
	events chan tunnel.ExecEvent
}

func (r *execRecoveryRemote) Events() <-chan tunnel.ExecEvent { return r.events }

// Signal actual CLI output before deliberately losing the initial attachment.
// Queuing an event on the remote does not establish that the client received it.
type execRecoveryOutput struct {
	bytes.Buffer
	observed chan struct{}
	once     sync.Once
}

func (w *execRecoveryOutput) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if bytes.Contains(w.Buffer.Bytes(), []byte("before")) {
		w.once.Do(func() { close(w.observed) })
	}
	return n, err
}

func TestExecRecoveryKeepsItsBudgetAfterTransientReplacementHandshake(t *testing.T) {
	for _, transient := range []bool{true, false} {
		t.Run(fmt.Sprintf("transient=%t", transient), func(t *testing.T) { runExecRecoveryHandshake(t, transient) })
	}
}

func execCommandBrokerFixture(
	t *testing.T, descriptors *atomic.Int32, online bool, change ...func(*api.UserMachine),
) (string, localapi.Paths, localapi.ServerConfig) {
	t.Helper()
	_, configPath := localDaemonReadinessTestConfig(t, true)
	machine := api.UserMachine{
		ID: "machine_target", Alias: "target", EnvironmentID: "environment_target",
		State: "online", Online: online, InstallationGeneration: 1,
		Platform: runtime.GOOS, WorkspaceRoot: filepath.Dir(configPath),
	}
	if !online {
		machine.State = "offline"
	}
	for _, apply := range change {
		apply(&machine)
	}
	backend := execRecoveryBackend(t, machine, descriptors)
	t.Cleanup(backend.Close)
	writeTestProfile(t, filepath.Dir(configPath), configPath, backend.URL)
	state, err := identity.Open(identity.Config{StateRoot: helperconfig.RuntimeRoot()})
	if err != nil {
		t.Fatal(err)
	}
	registration, err := state.Registration()
	if err != nil {
		t.Fatal(err)
	}
	registration.ServerURL = backend.URL
	if err = state.SaveRegistration(registration); err != nil {
		t.Fatal(err)
	}
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	snapshot := localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: 1, ObservedAt: time.Now(), DaemonState: "ready", DaemonVersion: "dev"}
	store, err := localapi.NewSnapshotStore(&snapshot)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := commandLocalAPIServerConfig(paths.SocketPath, store)
	if err != nil {
		t.Fatal(err)
	}
	return configPath, paths, cfg
}

func runExecRecoveryHandshake(t *testing.T, transient bool) {
	var opens, descriptors atomic.Int32
	configPath, paths, cfg := execCommandBrokerFixture(t, &descriptors, true)
	output := &execRecoveryOutput{observed: make(chan struct{})}
	var operation atomic.Value
	bridges := make(chan struct{}, 3)
	var started atomic.Int32
	defer func() {
		for n := int32(0); n < started.Load(); n++ {
			select {
			case <-bridges:
			case <-time.After(time.Second):
				t.Error("exec bridge cleanup did not finish")
			}
		}
	}()
	fixtureCtx, stopFixture := context.WithCancel(t.Context())
	defer stopFixture()
	cfg.PeerStreams = execRecoveryBroker(func(ctx context.Context, _ localapi.Peer, r localapi.PeerStreamRequest) (net.Conn, error) {
		n := opens.Add(1)
		var request tunnel.ExecRequest
		if json.Unmarshal(r.Payload, &request) != nil || r.Consumer != "exec" {
			return nil, errors.New("invalid exec fixture request")
		}
		if n == 1 {
			operation.Store(request.OperationID)
			if request.FromSequence != 0 {
				t.Error("initial request was not a start")
			}
		} else {
			// The command fetches no descriptor of its own on recovery: the daemon's broker decides the attachment's authority.
			if request.OperationID != operation.Load().(string) || request.FromSequence != 2 || r.Credential != "" {
				t.Errorf("recovery binding: operation=%t cursor=%d credential=%t", request.OperationID == operation.Load().(string), request.FromSequence, r.Credential != "")
			}
		}
		if n == 2 {
			if transient {
				return nil, execRecoveryHandshakeEOF{}
			}
			return nil, api.ErrUnauthenticated
		}
		if n > 3 {
			t.Error("recovery exceeded existing budget")
			return nil, errors.New("excess recovery")
		}
		client, server := net.Pipe()
		remote := &execRecoveryRemote{events: make(chan tunnel.ExecEvent, 3)}
		if n == 1 {
			remote.events <- tunnel.ExecEvent{OperationID: request.OperationID, State: "started"}
			remote.events <- tunnel.ExecEvent{OperationID: request.OperationID, EventSequence: 1, Stream: "stdout", Data: []byte("before")}
		} else {
			remote.events <- tunnel.ExecEvent{OperationID: request.OperationID, EventSequence: 2, Stream: "stdout", Data: []byte("after")}
			remote.events <- tunnel.ExecEvent{OperationID: request.OperationID, EventSequence: 3, State: "exited", Result: &tunnel.ExecResult{Code: 0}}
		}
		if n == 1 {
			go func() {
				select {
				case <-output.observed:
				case <-fixtureCtx.Done():
				}
				close(remote.events)
			}()
		} else {
			close(remote.events)
		}
		started.Add(1)
		go func() {
			defer func() { bridges <- struct{}{} }()
			_ = tunnel.ServeLocalPeerTerminalConn(t.Context(), server, remote, nil)
		}()
		return client, nil
	})
	server, err := localapi.NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	defer stopLocalDaemonReadinessServer(t, cancel, done)
	waitForCommandSocket(t, paths.SocketPath)
	command := newRootCommand()
	var stderr bytes.Buffer
	out := output
	command.SetOut(out)
	command.SetErr(&stderr)
	// The fixture drives stdin itself: the inherited test-process stdin is not a readable pipe on Windows CI and its fatal
	// read error races event delivery (opens=1, or opens=3 with output "before"). EOF closes input cleanly.
	command.SetIn(bytes.NewReader(nil))
	command.SetArgs([]string{"--config", configPath, "--no-customization", "exec", "target", "--", "fixture-command"})
	// The command prints only a safe sentence; the observed failures carry what ended each attachment, which is the one
	// thing a failing Windows runner cannot otherwise show (this test failed there without a visible cause).
	var faultsMu sync.Mutex
	var faults []string
	restoreFaults := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		faultsMu.Lock()
		faults = append(faults, fmt.Sprintf("%s errno=%d chain=%v", f.ErrorType, f.Errno, f.ErrorChain))
		faultsMu.Unlock()
	})
	defer restoreFaults()
	commandCtx, finish := context.WithTimeout(t.Context(), 5*time.Second)
	defer finish()
	err = command.ExecuteContext(commandCtx)
	faultsMu.Lock()
	observed := strings.Join(faults, " | ")
	faultsMu.Unlock()
	if transient {
		if err != nil || opens.Load() != 3 || descriptors.Load() != 0 || out.String() != "beforeafter" {
			t.Fatalf("replacement handshake consumed recovery: opens=%d descriptors=%d output=%q err=%v observed=%s", opens.Load(), descriptors.Load(), out.String(), err, observed)
		}
	} else if err == nil || opens.Load() != 2 || descriptors.Load() != 0 || out.String() != "before" {
		t.Fatalf("authoritative rejection was retried: opens=%d descriptors=%d output=%q err=%v observed=%s", opens.Load(), descriptors.Load(), out.String(), err, observed)
	}
}

type unansweredPeerFailure struct{}

func (unansweredPeerFailure) Error() string            { return "private peer dial failure" }
func (unansweredPeerFailure) TransportRetryable() bool { return true }

// A machine that just stopped is still listed online, and nothing answers the dial to it. Text and JSON name it and do
// not claim it is offline: the server has not said so.
func TestExecUnansweredDialToAListedOnlineMachineSaysItCouldNotReachIt(t *testing.T) {
	for _, jsonOutput := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%t", jsonOutput), func(t *testing.T) {
			var descriptors atomic.Int32
			configPath, paths, cfg := execCommandBrokerFixture(t, &descriptors, true)
			cfg.PeerStreams = execRecoveryBroker(func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (net.Conn, error) {
				return nil, unansweredPeerFailure{}
			})
			server, err := localapi.NewServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- server.Run(ctx) }()
			defer stopLocalDaemonReadinessServer(t, cancel, done)
			waitForCommandSocket(t, paths.SocketPath)
			var stdout, stderr bytes.Buffer
			args := []string{"--config", configPath, "--no-customization", "exec", "target"}
			if jsonOutput {
				args = append(args, "--json")
			}
			args = append(args, "--", "fixture-command")
			if code := run(t.Context(), args, &stdout, &stderr); code != 255 {
				t.Fatalf("exit code=%d, want 255; stderr=%q", code, stderr.String())
			}
			output := stderr.String()
			if jsonOutput {
				output = stdout.String()
			}
			if !strings.Contains(output, "Paperboat could not reach target. It may be offline") || strings.Contains(output, "target is offline") || strings.Contains(output, "private peer") {
				t.Fatalf("output=%q", output)
			}
		})
	}
}

// Someone who was only given files on a machine is told so by pb connect and pb exec, without a raw code. The same
// failures of a person who may use it, or a server that does not say, keep their own words.
func TestConnectAndExecNameAMissingPermissionOnlyWhenTheServerDoes(t *testing.T) {
	shared := func(permissions ...string) func(*api.UserMachine) {
		return func(m *api.UserMachine) { m.Ownership, m.Permissions = "team", permissions }
	}
	const ask = " on target. Ask its owner or team admin."
	for name, test := range map[string]struct {
		machine func(*api.UserMachine)
		args    []string
		want    string
		refused bool
	}{
		"connect, files only":      {shared("files"), []string{"connect", "target"}, "You may not open terminals" + ask, true},
		"connect, terminals given": {shared("files", "terminal"), []string{"connect", "target"}, "Machine was not found", false},
		"exec, files only":         {shared("files"), []string{"exec", "target", "--", "hostname"}, "You may not run commands" + ask, true},
		"exec json, files only":    {shared("files"), []string{"exec", "target", "--json", "--", "hostname"}, "You may not run commands" + ask, true},
		"exec, commands given":     {shared("files", "exec"), []string{"exec", "target", "--", "hostname"}, "did not open the connection", false},
		"exec, own machine":        {func(m *api.UserMachine) { m.Ownership = "personal" }, []string{"exec", "target", "--", "hostname"}, "did not open the connection", false},
	} {
		t.Run(name, func(t *testing.T) {
			var descriptors atomic.Int32
			configPath, paths, cfg := execCommandBrokerFixture(t, &descriptors, true, test.machine)
			cfg.PeerStreams = execRecoveryBroker(func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (net.Conn, error) {
				return nil, errors.New("private peer admission failure")
			})
			server, err := localapi.NewServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- server.Run(ctx) }()
			defer stopLocalDaemonReadinessServer(t, cancel, done)
			waitForCommandSocket(t, paths.SocketPath)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{"--config", configPath, "--no-customization"}, test.args...), &stdout, &stderr)
			output := stdout.String() + stderr.String()
			if code == 0 || !strings.Contains(output, test.want) || strings.Contains(output, "You may not") != test.refused ||
				test.refused && (strings.Contains(output, "user_machine_not_found") || strings.Contains(output, "peer_stream") || strings.Contains(output, "bugreport")) {
				t.Fatalf("exit code=%d output=%q", code, output)
			}
		})
	}
}

func execRecoveryBackend(t *testing.T, machine api.UserMachine, descriptors *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/machines":
			writeAPIData(t, w, map[string]any{"items": []api.UserMachine{machine}, "pagination": api.Pagination{Limit: 200, Total: 1}})
		case "/v1/workspaces": // an unknown name is also looked up in the account's team workspaces
			writeAPIData(t, w, map[string]any{"items": []map[string]string{{"id": "personal", "name": "Personal", "kind": "personal", "role": "owner"}}})
		case "/v1/machines/machine_target": // asked after a connection ended: this one is still allowed
			writeAPIData(t, w, machine)
		case "/healthz":
			w.WriteHeader(200)
		case "/v1/machines/machine_target/connection-descriptor": // what an account without terminals there is told
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"user_machine_not_found","message":"Machine was not found."}}`))
		case "/v1/machines/machine_target/update-status":
			writeAPIData(t, w, map[string]any{})
		case "/v1/machines/machine_target/exec-descriptor":
			var body struct {
				OperationID string `json:"operation_id"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid descriptor request")
				w.WriteHeader(400)
				return
			}
			n := descriptors.Add(1)
			expires := time.Now().Add(time.Minute)
			writeAPIData(t, w, api.ExecDescriptor{OperationID: body.OperationID, Environment: api.Environment{ID: machine.EnvironmentID, Kind: "machine", ResourceID: machine.ID, State: "ready", Root: machine.WorkspaceRoot}, Auth: api.AuthMaterial{Method: "bearer", Token: fmt.Sprintf("renewed_%d", n), ExpiresAt: expires, Scopes: []string{"exec:operate"}, AccessSessionID: fmt.Sprintf("access_%d", n)}, ExpiresAt: expires})
		default:
			t.Errorf("unexpected API path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
}

func TestExecOfflineTargetReportsCertainFailureWithoutOpeningStream(t *testing.T) {
	// the wait for a restarting host is not what this test is about
	blip := withMachineBlip(t.Context(), 50*time.Millisecond, 150*time.Millisecond)
	for _, jsonOutput := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%t", jsonOutput), func(t *testing.T) {
			var descriptors, opens atomic.Int32
			configPath, paths, cfg := execCommandBrokerFixture(t, &descriptors, false)
			cfg.PeerStreams = execRecoveryBroker(func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (net.Conn, error) {
				opens.Add(1)
				return nil, errors.New("private peer admission failure")
			})
			server, err := localapi.NewServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- server.Run(ctx) }()
			defer stopLocalDaemonReadinessServer(t, cancel, done)
			waitForCommandSocket(t, paths.SocketPath)
			var stdout, stderr bytes.Buffer
			args := []string{"--config", configPath, "--no-customization", "exec", "target"}
			if jsonOutput {
				args = append(args, "--json")
			}
			args = append(args, "--", "fixture-command")
			code := run(blip, args, &stdout, &stderr)
			// 255 is the reserved "nothing ran" code, in human and JSON mode alike. The message names the machine.
			if code != 255 {
				t.Fatalf("offline exit code=%d, want 255", code)
			}
			if jsonOutput {
				var event struct {
					ErrorCode string `json:"error_code"`
					Detail    string `json:"detail"`
					Changed   bool   `json:"changed"`
					Uncertain bool   `json:"uncertain"`
				}
				if err := json.Unmarshal(stdout.Bytes(), &event); err != nil {
					t.Fatal(err)
				}
				if event.ErrorCode != "machine_offline" || event.Changed || event.Uncertain ||
					!strings.Contains(event.Detail, "target is offline") || !strings.Contains(event.Detail, "retry") {
					t.Fatalf("offline outcome=%+v", event)
				}
			} else if !strings.Contains(stderr.String(), "target is offline") || !strings.Contains(stderr.String(), "retry") {
				t.Fatalf("offline guidance missing: %q", stderr.String())
			}
			if opens.Load() != 0 || descriptors.Load() != 0 {
				t.Fatalf("offline admission attempts=%d descriptors=%d", opens.Load(), descriptors.Load())
			}
			if strings.Contains(stdout.String()+stderr.String(), "private peer") {
				t.Fatal("private failure escaped")
			}
		})
	}
}
