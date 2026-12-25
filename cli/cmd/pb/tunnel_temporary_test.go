package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

// runWithoutAPI runs pb where any request to the server is a failure.
func runWithoutAPI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { t.Fatalf("pb %v reached the server", args); return nil, nil }
	deps.isTerminal = func(*cobra.Command) bool { return false }
	command := newRootCommand()
	var out strings.Builder
	command.SetOut(&out)
	command.SetErr(&out)
	command.SetArgs(args)
	err := command.ExecuteContext(context.WithValue(t.Context(), tunnelDependenciesKey{}, deps))
	return out.String(), err
}

// A mistyped command shares nothing and says how to share.
func TestAWordIsNotSomethingToShare(t *testing.T) {
	for _, args := range [][]string{{"tunnel", "web"}, {"tunnel", "web", "3000"}} {
		_, err := runWithoutAPI(t, args...)
		if err == nil || !errors.Is(err, errUsage) {
			t.Fatalf("%v = %v, want a usage error", args, err)
		}
		message := commandFailureMessage(err, classifyCommandFailure(err))
		if !strings.Contains(message, "web is not a command of pb tunnel") || !strings.Contains(message, "`pb tunnel 3000`") {
			t.Fatalf("%v message = %q", args, message)
		}
	}
}

func TestTunnelWithoutATargetOrTerminal(t *testing.T) {
	if out, err := runWithoutAPI(t, "tunnel"); err != nil || !strings.Contains(out, "pb tunnel [port|url|path]") {
		t.Fatalf("pb tunnel = %q, %v; want the help", out, err)
	}
	for _, args := range [][]string{{"tunnel", "--json"}, {"tunnel", "--private"}} {
		if _, err := runWithoutAPI(t, args...); !errors.Is(err, errUsage) {
			t.Fatalf("%v = %v, want a usage error", args, err)
		}
	}
}

func TestEveryTunnelSubcommandWinsOverATarget(t *testing.T) {
	root := newRootCommand()
	tunnel := tunnelCobraCommandV1()
	for _, child := range tunnel.Commands() {
		found, _, err := root.Find([]string{"tunnel", child.Name()})
		if err != nil || found.Name() != child.Name() {
			t.Errorf("pb tunnel %s = %v, %v", child.Name(), found, err)
		}
	}
}

// A port, a URL and a socket path are each shared as the origin they name.
func TestTunnelSharesAPortAURLAndASocket(t *testing.T) {
	targets := map[string]string{"3000": "http 127.0.0.1:3000", "https://localhost:8443": "https localhost:8443"}
	if runtime.GOOS != "windows" {
		targets["/tmp/x.sock"] = "unix /tmp/x.sock"
	}
	for target, want := range targets {
		var origin string
		server := newTemporaryCommandServer(t, func(r *http.Request, body map[string]any) (any, string, int) {
			if r.Method+" "+r.URL.Path == "POST /v1/tunnels" {
				sent, _ := body["origin"].(map[string]any)
				origin = fmt.Sprint(sent["scheme"], " ", sent["address"])
			}
			return map[string]any{}, "", http.StatusNotFound
		})
		deps := defaultTunnelDependencies()
		deps.client = func(*cobra.Command) (*api.Client, error) {
			return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), nil
		}
		deps.machineID = func() (string, error) { return "machine_cli", nil }
		deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
			return &cliTemporaryCarrier{ready: make(chan struct{})}, nil
		}
		command := newRootCommand()
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		command.SetArgs([]string{"tunnel", target})
		err := command.ExecuteContext(context.WithValue(t.Context(), tunnelDependenciesKey{}, deps))
		server.Close()
		if err == nil || origin != want {
			t.Errorf("pb tunnel %s asked for %q, want %q (err %v)", target, origin, want, err)
		}
	}
}

// The domain wait of a tunnel made permanent elsewhere ends without a failure.
func TestDomainWaitEndsQuietlyWhenTheTunnelWasMadePermanent(t *testing.T) {
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		lasting := validCommandTunnel()
		w.Header().Set("ETag", lasting.ETag)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": lasting})
	})
	client, err := deps.client(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err = observeTemporaryDomainChanges(ctx, client, "tun_1", []string{"app.example.com"}, func(api.TunnelDomain) error {
		t.Error("reported a domain")
		return nil
	})
	if err != nil || ctx.Err() != nil {
		t.Fatalf("domain wait = %v, %v", err, ctx.Err())
	}
}

// A temporary tunnel ends by itself anyway, so only deleting a lasting one asks.
func TestTunnelDeleteAsksOnlyForALastingTunnel(t *testing.T) {
	var deleted []string
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var doc any
		lasting := validCommandTunnel()
		temporary := temporaryCommandLease("tun_temporary", "machine_cli", "session_cli", "local_lease", "http", "127.0.0.1:3000", "ready")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/tunnels/tun_1":
			w.Header().Set("ETag", lasting.ETag)
			doc = lasting
		case "GET /v1/tunnels/tun_temporary":
			w.Header().Set("ETag", `"ptv1:tunnel:dHVuX3RlbXBvcmFyeQ:1"`)
			doc = temporary
		case "DELETE /v1/tunnels/tun_temporary":
			deleted = append(deleted, r.URL.Path)
			temporary["state"], temporary["endpoint_state"], temporary["endpoint"], temporary["desired_state"] = "stopped", "ended", "", "deleted"
			doc = temporary
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": doc})
	})
	if _, stderr, err := executeAdversarialTunnelCommand(t, deps, "delete", "tun_1"); err == nil || !strings.Contains(stderr, "--yes") || len(deleted) != 0 {
		t.Fatalf("lasting tunnel deleted without asking: %q %v %v", stderr, err, deleted)
	}
	if out, _, err := executeAdversarialTunnelCommand(t, deps, "delete", "tun_temporary"); err != nil || len(deleted) != 1 || !strings.Contains(out, "Deleted tunnel tun_temporary") {
		t.Fatalf("temporary tunnel: %q %v %v", out, err, deleted)
	}
}

// The list leaves ended temporary tunnels out; their ID still names them.
func TestEndedTemporaryTunnelIsFoundByID(t *testing.T) {
	server := newTemporaryCommandServer(t, func(r *http.Request, _ map[string]any) (any, string, int) {
		switch r.URL.Path {
		case "/v1/tunnels":
			return map[string]any{"items": []any{}}, "", http.StatusOK
		case "/v1/tunnels/prv_ended":
			ended := temporaryCommandLease("prv_ended", "machine_cli", "session_cli", "foreground", "http", "127.0.0.1:3000", "expired")
			ended["endpoint_state"], ended["endpoint"] = "ended", ""
			return ended, `"ptv1:tunnel:cHJ2X2VuZGVk:1"`, http.StatusOK
		}
		return nil, "", http.StatusNotFound
	})
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	if id, err := resolveTunnelSelector(t.Context(), client, "prv_ended"); err != nil || id != "prv_ended" {
		t.Fatalf("ended temporary tunnel = %q, %v", id, err)
	}
	var refusal *api.APIError
	if _, err := resolveTunnelSelector(t.Context(), client, "prv_missing"); !errors.As(err, &refusal) || refusal.Code != "tunnel_not_found" {
		t.Fatalf("missing tunnel = %v", err)
	}
}

func TestTunnelMakePermanentByNameAndByID(t *testing.T) {
	for _, selector := range []string{"quick", "prv_1"} {
		server := &permanentAPI{}
		if out, err := runMakePermanent(t, server, selector); err != nil || !slices.Equal(server.requests, []string{"POST /v1/tunnels/prv_1/make-permanent {}"}) {
			t.Fatalf("%s: %q %v, requests %q", selector, out, err, server.requests)
		}
	}
}

// The one list shows both kinds; --state is sent as asked and nothing else is added.
func TestTunnelListShowsBothKindsAndSendsTheStateFilter(t *testing.T) {
	var states []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "GET /v1/tunnels" || r.URL.Query().Get("limit") != "100" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		states = append(states, r.URL.Query().Get("state"))
		temporary := temporaryCommandLease("prv_cli_2", "machine_cli", "session_cli", "foreground", "https", "localhost:8443", "ready")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": []any{validCommandTunnel(), temporary}}})
	}))
	defer server.Close()
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) {
		return api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client()), nil
	}
	out, _, err := executeAdversarialTunnelCommand(t, deps, "list")
	if err != nil || !strings.Contains(out, "demo") || !strings.Contains(out, "quiet-river-7") || !strings.Contains(out, "temporary, ready") {
		t.Fatalf("list = %q, %v", out, err)
	}
	if _, _, err := executeAdversarialTunnelCommand(t, deps, "list", "--state", "stopped"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(states, ",") != ",stopped" {
		t.Fatalf("state filters = %q", states)
	}
}

type temporaryCompletionSource []localapi.CompletionItem

func (s temporaryCompletionSource) Completions(context.Context) (localapi.CompletionSnapshot, error) {
	return localapi.CompletionSnapshot{Schema: localapi.CompletionSchemaV1, ObservedAt: time.Now().UTC(), Items: s}, nil
}

// Stopping a temporary tunnel with <TAB> offered nothing: one server list call took ~1.7 s against a 200 ms completion deadline.
// It reads the daemon's cached live temporary tunnels instead and never calls the server.
func TestTunnelDeleteCompletionReadsTheDaemonCache(t *testing.T) {
	root := commandRuntimeTestRoot(t)
	runtimeRoot := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_RUNTIME_DIR", runtimeRoot)
	t.Setenv("TMPDIR", runtimeRoot)
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { t.Fatal("completion called the server"); return nil, nil }
	paths, err := hostDependenciesOf(t.Context()).daemonPaths()
	if err != nil {
		t.Fatal(err)
	}
	snapshot := localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: 1, ObservedAt: time.Now().UTC(), DaemonState: "ready", DaemonVersion: "dev", Machines: []localapi.MachineStatus{}}
	store, err := localapi.NewSnapshotStore(&snapshot)
	if err != nil {
		t.Fatal(err)
	}
	config, err := commandLocalAPIServerConfig(paths.SocketPath, store)
	if err != nil {
		t.Fatal(err)
	}
	config.Completions = temporaryCompletionSource{
		{Kind: "tunnel", Value: "prv_cli_3", Description: "ready"},
		{Kind: "tunnel", Value: "prv_other", Description: "ready"},
		{Kind: "machine", Value: "prv_cli_machine", Description: "online"},
		{Kind: "transfer_target", Value: "tablet", Description: "online"},
		{Kind: "transfer_tag", Value: "tag:ci", Description: "Machines with this tag"},
	}
	server, err := localapi.NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitForCommandSocket(t, paths.SocketPath)

	command := &cobra.Command{}
	command.SetContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps))
	deleteCommand, _, err := newRootCommand().Find([]string{"tunnel", "delete"})
	if err != nil || deleteCommand.ValidArgsFunction == nil {
		t.Fatalf("tunnel delete completion missing: command=%v err=%v", deleteCommand, err)
	}
	if values, _ := tunnelCompletion(command, nil, "prv_cli"); len(values) != 1 || values[0] != "prv_cli_3\tready" {
		t.Fatalf("completion = %q", values)
	}
	send, _, err := newRootCommand().Find([]string{"send"})
	if err != nil {
		t.Fatal(err)
	}
	to, _ := send.GetFlagCompletionFunc("to")
	for prefix, want := range map[string]string{"": "tablet tag:ci all", "ta": "tablet tag:ci", "tag:": "tag:ci", "a": "all", "x": ""} {
		values, _ := to(command, []string{"notes.txt"}, prefix)
		var names []string
		for _, value := range values {
			name, _, _ := strings.Cut(value, "\t")
			names = append(names, name)
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("--to %q offers %q, want %q", prefix, got, want)
		}
	}
}
