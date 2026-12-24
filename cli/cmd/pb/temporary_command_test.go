package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/spf13/cobra"
)

func TestParseTemporaryTarget(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		scheme  string
		address string
		path    string
		invalid bool
		// A Unix socket target is a rooted POSIX path, which Windows refuses as not absolute.
		posixPath bool
	}{
		{name: "port", input: "3000", scheme: "http", address: "127.0.0.1:3000"},
		{name: "http URL", input: "http://localhost:3000", scheme: "http", address: "localhost:3000"},
		{name: "https IPv6 URL", input: "https://[::1]:8443", scheme: "https", address: "[::1]:8443"},
		{name: "h2c URL", input: "h2c://127.0.0.1:8080", scheme: "h2c", address: "127.0.0.1:8080"},
		{name: "tcp URL", input: "tcp://relay.example.test:9000", scheme: "tcp", address: "relay.example.test:9000"},
		{name: "Unix URL", input: "unix:///run/my-app.sock", scheme: "unix", address: "/run/my-app.sock", posixPath: true},
		{name: "absolute Unix path", input: "/tmp/my-app.sock", scheme: "unix", address: "/tmp/my-app.sock", posixPath: true},
		{name: "zero port", input: "0", invalid: true},
		{name: "too large port", input: "65536", invalid: true},
		{name: "relative path", input: "./app.sock", invalid: true},
		{name: "http default port", input: "http://localhost", scheme: "http", address: "localhost:80"},
		{name: "https default port", input: "https://app.local/", scheme: "https", address: "app.local:443"},
		{name: "URL path", input: "http://localhost:3000/health", scheme: "http", address: "localhost:3000", path: "/health"},
		{name: "URL path and query", input: "http://localhost:3000/a/b?x=1", scheme: "http", address: "localhost:3000", path: "/a/b?x=1"},
		{name: "tcp missing port", input: "tcp://relay.example.test", invalid: true},
		{name: "tcp path", input: "tcp://relay.example.test:9000/x", invalid: true},
		{name: "URL userinfo", input: "http://user:password@localhost:3000", invalid: true},
		{name: "URL fragment", input: "http://localhost:3000/#top", invalid: true},
		{name: "unsupported scheme", input: "ftp://localhost:21", invalid: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseTemporaryTarget(test.input)
			if test.invalid || test.posixPath && runtime.GOOS == "windows" {
				if err == nil || !errors.Is(err, ErrTemporaryInvalidTarget) {
					t.Fatalf("error = %v, want ErrTemporaryInvalidTarget", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Scheme != test.scheme || got.Address != test.address || got.Path != test.path {
				t.Fatalf("target = %#v, want scheme=%q address=%q", got, test.scheme, test.address)
			}
		})
	}
}

func TestTemporaryCommandSurfaceAndHelp(t *testing.T) {
	root := newRootCommand()
	temporaryCommandOf, remaining, err := root.Find([]string{"preview"})
	if err != nil || len(remaining) != 0 || temporaryCommandOf == root {
		t.Fatalf("temporary tunnel lookup command=%v remaining=%v err=%v", temporaryCommandOf, remaining, err)
	}
	for _, child := range []string{"list", "stop"} {
		entry, remaining, err := root.Find([]string{"preview", child})
		if err != nil || len(remaining) != 0 || entry == root {
			t.Fatalf("preview %s lookup command=%v remaining=%v err=%v", child, entry, remaining, err)
		}
	}
	for _, removed := range []string{"create", "revoke", "serve", "previews"} {
		entry, remaining, err := root.Find(strings.Fields(removed))
		if err != nil || entry != root || len(remaining) != 1 {
			t.Fatalf("removed command %q is discoverable: command=%v remaining=%v err=%v", removed, entry, remaining, err)
		}
	}
	for _, flagName := range []string{"public", "private", "team", "allow", "ttl", "background", "domain", "json"} {
		if temporaryCommandOf.Flags().Lookup(flagName) == nil {
			t.Fatalf("temporary tunnel missing --%s", flagName)
		}
	}
	for _, removed := range []string{"name", "machine", "indefinite", "detach", "listen-port"} {
		if temporaryCommandOf.Flags().Lookup(removed) != nil {
			t.Fatalf("temporary tunnel exposes removed --%s", removed)
		}
	}

	var help bytes.Buffer
	helpRoot := newRootCommand()
	helpRoot.SetOut(&help)
	helpRoot.SetErr(&help)
	helpRoot.SetArgs([]string{"preview", "--help"})
	if err := helpRoot.ExecuteContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	text := help.String()
	for _, want := range []string{"pb preview <port|url|path>", "--public", "--private", "--team", "--ttl", "--background", "--domain", "--json", "list", "status", "stop", "delete"} {
		if !strings.Contains(text, want) {
			t.Fatalf("help missing %q: %s", want, text)
		}
	}
	for _, removed := range []string{"--name", "temporary tunnel create", "revoke"} {
		if strings.Contains(text, removed) {
			t.Fatalf("help contains removed %q: %s", removed, text)
		}
	}

	stop, _, err := root.Find([]string{"preview", "stop"})
	if err != nil || stop.ValidArgsFunction == nil {
		t.Fatalf("preview stop completion missing: command=%v err=%v", stop, err)
	}
}

// --host-header names the Host the origin receives: a bare host name (a pasted http(s):// URL gives its host).
func TestHostHeaderFlagIsValidatedBeforeAnythingStarts(t *testing.T) {
	for name, args := range map[string][]string{
		"with a port": {"3000", "--host-header", "app.example.test:8080"},
		"a URL path":  {"3000", "--host-header", "https://app.example.test/x"},
		"white space": {"3000", "--host-header", "a b"},
		"tcp target":  {"tcp://127.0.0.1:22", "--host-header", "app.example.test"},
	} {
		for _, start := range [][]string{{"preview"}, {"tunnel", "create", "demo"}} {
			command := newRootCommand()
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs(append(slices.Clone(start), args...))
			err := command.Execute()
			if err == nil || !errors.Is(err, ErrTemporaryInvalidTarget) || !strings.Contains(err.Error(), "--host-header") {
				t.Errorf("%v, %s: err = %v, want ErrTemporaryInvalidTarget naming --host-header", start, name, err)
			}
		}
	}
}

// G-48: a refused temporary tunnel ttl or target is told to the user, not "could not finish the command".
func TestTemporaryRefusalsNameTheirLimit(t *testing.T) {
	for _, test := range []struct {
		args []string
		kind error
		want string
	}{
		{[]string{"3000", "--ttl", "25h"}, ErrTemporaryInvalidDuration, "ttl must not exceed 24h"},
		{[]string{"70000"}, ErrTemporaryInvalidTarget, "port must be between 1 and 65535"},
		{[]string{"ftp://localhost:21"}, ErrTemporaryInvalidTarget, "unsupported target scheme"},
	} {
		command := temporaryCommand()
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		command.SetArgs(test.args)
		err := command.Execute()
		if !errors.Is(err, test.kind) {
			t.Fatalf("%v: err = %v, want %v", test.args, err, test.kind)
		}
		if message := commandFailureMessage(err, classifyCommandFailure(err)); !strings.Contains(message, test.want) {
			t.Fatalf("%v: message = %q, want it to contain %q", test.args, message, test.want)
		}
	}
}

func TestTemporaryForegroundPublishesCanonicalResourceOnlyAfterReadiness(t *testing.T) {
	var requestsMu sync.Mutex
	var requests []string
	var ownerSessionID string
	server := newTemporaryCommandServer(t, func(r *http.Request, body map[string]any) (any, string, int) {
		requestsMu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		requestsMu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case http.MethodPost + " /v1/tunnels":
			target, ok := body["origin"].(map[string]any)
			if !ok || target["scheme"] != "http" || target["address"] != "127.0.0.1:3000" {
				t.Fatalf("create origin = %#v", body["origin"])
			}
			if body["access_mode"] != nil { // the workspace's default applies
				t.Fatalf("create access_mode = %#v", body["access_mode"])
			}
			ownerSessionID = requestLease(body)["owner_session_id"].(string)
			return temporaryCommandLease("prv_cli_1", "machine_cli", ownerSessionID, "foreground", "http", "127.0.0.1:3000", "connecting"), `"ptv1:tunnel:cHJ2X2NsaV8x:1"`, http.StatusOK
		case http.MethodGet + " /v1/tunnels/prv_cli_1": // was it made permanent?
			return nil, "", http.StatusNotFound
		case http.MethodDelete + " /v1/tunnels/prv_cli_1":
			value := temporaryCommandLease("prv_cli_1", "machine_cli", ownerSessionID, "foreground", "http", "127.0.0.1:3000", "stopped")
			value["allocation_state"] = "released"
			value["edge_state"] = "down"
			return value, `"ptv1:tunnel:cHJ2X2NsaV8x:2"`, http.StatusOK
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
			return nil, "", http.StatusNotFound
		}
	})
	defer server.Close()

	client := api.New(server.URL, config.Credential{AccessToken: "test-token"}, server.Client())
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return client, nil }
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	carrier := &cliTemporaryCarrier{ready: make(chan struct{})}
	deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
		return carrier, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	command := temporaryCommand()
	var output lockedTemporaryWriter
	command.SetOut(&output)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"3000", "--json"})
	result := make(chan error, 1)
	go func() { result <- command.ExecuteContext(context.WithValue(ctx, tunnelDependenciesKey{}, deps)) }()
	select {
	case <-carrier.ready:
	case <-time.After(30 * time.Second):
		t.Fatal("carrier did not receive the lease")
	}
	deadline := time.After(30 * time.Second)
	for output.Len() == 0 {
		select {
		case <-deadline:
			t.Fatal("temporary tunnel command did not publish output after readiness")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	var resource api.TunnelLease
	outputBytes := output.Bytes()
	if err := json.Unmarshal(outputBytes, &resource); err != nil {
		t.Fatalf("JSON output = %q: %v", string(outputBytes), err)
	}
	if resource.State != "ready" || resource.Endpoint == "" || resource.Target.Address != "127.0.0.1:3000" {
		t.Fatalf("resource = %#v", resource)
	}
	if strings.Contains(output.String(), "credential") || strings.Contains(output.String(), "token") {
		t.Fatalf("JSON output contains secret-bearing field: %s", string(outputBytes))
	}
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("temporary tunnel command did not stop after context cancellation")
	}
	requestsMu.Lock()
	gotRequests := append([]string(nil), requests...)
	requestsMu.Unlock()
	if strings.Join(gotRequests, ",") != "POST /v1/tunnels,DELETE /v1/tunnels/prv_cli_1,GET /v1/tunnels/prv_cli_1" {
		t.Fatalf("requests = %v", gotRequests)
	}
}

func TestTemporaryForegroundProductionOwnerLeaseBindsCreateAndReleasesOnExit(t *testing.T) {
	var leaseOwner string
	apiServer := newTemporaryCommandServer(t, func(r *http.Request, body map[string]any) (any, string, int) {
		switch r.Method + " " + r.URL.Path {
		case http.MethodPost + " /v1/tunnels":
			owner, ok := requestLease(body)["owner_session_id"].(string)
			if !ok || !strings.HasPrefix(owner, "session_") || requestLease(body)["owner_session_kind"] != "local_lease" {
				t.Fatalf("create was not bound to a hostd-minted owner session: %#v", requestLease(body)["owner_session_id"])
			}
			leaseOwner = owner
			return temporaryCommandLease("prv_owner_1", "machine_cli", owner, "local_lease", "http", "127.0.0.1:3000", "connecting"), `"ptv1:tunnel:cHJ2X293bmVyXzE:1"`, http.StatusOK
		case http.MethodGet + " /v1/tunnels/prv_owner_1": // was it made permanent?
			return nil, "", http.StatusNotFound
		case http.MethodDelete + " /v1/tunnels/prv_owner_1":
			value := temporaryCommandLease("prv_owner_1", "machine_cli", leaseOwner, "local_lease", "http", "127.0.0.1:3000", "stopped")
			value["allocation_state"], value["edge_state"] = "released", "down"
			return value, `"ptv1:tunnel:cHJ2X293bmVyXzE:2"`, http.StatusOK
		default:
			t.Fatalf("unexpected API request %s %s", r.Method, r.URL.Path)
			return nil, "", http.StatusNotFound
		}
	})
	defer apiServer.Close()
	runtimeDone := make(chan struct{})
	registry, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{MachineID: "machine_cli", RuntimeDone: runtimeDone})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler := &recordingOwnerLeaseHandler{}
	ownerManager, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{MachineID: "machine_cli", ControlToken: "control_secret", Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler.next = ownerManager
	ownerServer := httptest.NewServer(ownerHandler)
	defer ownerServer.Close()
	ownerClient, err := tunnellease.NewLocalOwnerSessionClient(ownerServer.URL, "control_secret", ownerServer.Client())
	if err != nil {
		t.Fatal(err)
	}
	apiClient := api.New(apiServer.URL, config.Credential{AccessToken: "test-token"}, apiServer.Client())
	carrier := &productionOwnerLeaseCarrier{ready: make(chan struct{}), owner: make(chan string, 1)}
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return apiClient, nil }
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	deps.carrier = func(_ context.Context, _ tunnellease.LeaseTarget, _, ownerID string) (tunnellease.Carrier, error) {
		if ownerID != "" {
			t.Fatalf("production carrier received a CLI-generated owner ID %q", ownerID)
		}
		return carrier, nil
	}
	deps.owner = func() (*tunnellease.LocalOwnerSessionClient, error) { return ownerClient, nil }

	ctx, cancel := context.WithCancel(context.Background())
	command := temporaryCommand()
	var output lockedTemporaryWriter
	command.SetOut(&output)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"3000"})
	done := make(chan error, 1)
	go func() { done <- command.ExecuteContext(context.WithValue(ctx, tunnelDependenciesKey{}, deps)) }()
	var ownerID string
	select {
	case ownerID = <-carrier.owner:
	case <-time.After(30 * time.Second):
		t.Fatal("production carrier did not receive hostd owner session")
	}
	if ownerID == "" || !strings.HasPrefix(ownerID, "session_") {
		t.Fatalf("owner session = %q", ownerID)
	}
	select {
	case <-carrier.ready:
	case <-time.After(30 * time.Second):
		t.Fatal("production carrier did not report readiness")
	}
	outputDeadline := time.After(30 * time.Second)
	for output.Len() == 0 {
		select {
		case <-outputDeadline:
			t.Fatal("temporary tunnel command did not publish output")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("temporary tunnel command result=%v local_calls=%v", err, ownerHandler.methods())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("temporary tunnel command did not stop")
	}
	if ownerHandler.count(http.MethodPost) != 1 || ownerHandler.count(http.MethodDelete) != 1 {
		t.Fatalf("local owner lease calls = %v", ownerHandler.methods())
	}
}

func TestTemporaryBackgroundReturnsAfterReadyAndLeavesOwnershipWithDaemon(t *testing.T) {
	apiServer := newTemporaryCommandServer(t, func(r *http.Request, body map[string]any) (any, string, int) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tunnels" {
			t.Fatalf("unexpected API request %s %s", r.Method, r.URL.Path)
		}
		owner, _ := requestLease(body)["owner_session_id"].(string)
		expires, ok := body["expires_at"].(string)
		if !ok || expires == "" {
			t.Fatalf("missing background deadline: %#v", body)
		}
		deadline, err := time.Parse(time.RFC3339Nano, expires)
		if err != nil || time.Until(deadline) < temporaryUntilStoppedTTL-time.Minute || time.Until(deadline) > temporaryUntilStoppedTTL+time.Minute {
			t.Fatalf("default background deadline=%q err=%v", expires, err)
		}
		value := temporaryCommandLease("prv_background_1", "machine_cli", owner, "local_lease", "http", "127.0.0.1:3000", "connecting")
		value["lease_deadline"], value["user_deadline"] = expires, expires
		return value, `"ptv1:tunnel:cHJ2X2JhY2tncm91bmRfMQ:1"`, http.StatusOK
	})
	defer apiServer.Close()
	registry, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{MachineID: "machine_cli", RuntimeDone: make(chan struct{})})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler := &recordingOwnerLeaseHandler{}
	ownerManager, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{MachineID: "machine_cli", ControlToken: "control_secret", Registry: registry})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler.next = ownerManager
	ownerServer := httptest.NewServer(ownerHandler)
	defer ownerServer.Close()
	ownerClient, err := tunnellease.NewLocalOwnerSessionClient(ownerServer.URL, "control_secret", ownerServer.Client())
	if err != nil {
		t.Fatal(err)
	}
	apiClient := api.New(apiServer.URL, config.Credential{AccessToken: "test-token"}, apiServer.Client())
	carrier := &backgroundOwnerLeaseCarrier{productionOwnerLeaseCarrier: productionOwnerLeaseCarrier{ready: make(chan struct{}), owner: make(chan string, 1)}}
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return apiClient, nil }
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
		return carrier, nil
	}
	deps.owner = func() (*tunnellease.LocalOwnerSessionClient, error) { return ownerClient, nil }
	command := temporaryCommand()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"3000", "--background"})
	if err := command.ExecuteContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps)); err != nil {
		t.Fatal(err)
	}
	if ownerHandler.count(http.MethodPost) != 1 || ownerHandler.count(http.MethodDelete) != 0 {
		t.Fatalf("local owner calls = %v", ownerHandler.methods())
	}
	select {
	case owner := <-carrier.owner:
		if owner == "" {
			t.Fatal("empty daemon owner")
		}
	default:
		t.Fatal("daemon carrier did not receive owner")
	}
}

func TestTemporaryBackgroundStartupFailureCancelsAndReleasesDaemonOwnership(t *testing.T) {
	apiServer := newTemporaryCommandServer(t, func(r *http.Request, _ map[string]any) (any, string, int) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels" {
			return map[string]any{"error": map[string]string{"code": "tunnel_unavailable"}}, "", http.StatusServiceUnavailable
		}
		t.Fatalf("unexpected API request %s %s", r.Method, r.URL.Path)
		return nil, "", http.StatusNotFound
	})
	defer apiServer.Close()
	runtimeDone := make(chan struct{})
	registry, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{MachineID: "machine_cli", RuntimeDone: runtimeDone})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler := &recordingOwnerLeaseHandler{}
	ownerManager, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{MachineID: "machine_cli", ControlToken: "control_secret", Registry: registry, TTL: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler.next = ownerManager
	ownerServer := httptest.NewServer(ownerHandler)
	defer ownerServer.Close()
	ownerClient, err := tunnellease.NewLocalOwnerSessionClient(ownerServer.URL, "control_secret", ownerServer.Client())
	if err != nil {
		t.Fatal(err)
	}
	apiClient := api.New(apiServer.URL, config.Credential{AccessToken: "test-token"}, apiServer.Client())
	carrier := &productionOwnerLeaseCarrier{ready: make(chan struct{}), owner: make(chan string, 1)}
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return apiClient, nil }
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
		return carrier, nil
	}
	deps.owner = func() (*tunnellease.LocalOwnerSessionClient, error) { return ownerClient, nil }
	command := temporaryCommand()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"3000", "--background", "--ttl", "30m"})
	if err := command.ExecuteContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps)); err == nil {
		t.Fatal("temporary tunnel create unexpectedly succeeded")
	}
	if ownerHandler.count(http.MethodPost) != 1 || ownerHandler.count(http.MethodDelete) != 1 {
		t.Fatalf("local owner lease calls = %v", ownerHandler.methods())
	}
}

// An app that is not running yet does not stop pb preview, as the console publishes the same
// temporary tunnel: the CLI says so in one line and publishes, and the daemon keeps the temporary tunnel.
func TestTemporaryWithoutARunningAppPublishesAndSaysSo(t *testing.T) {
	apiServer := newTemporaryCommandServer(t, func(r *http.Request, body map[string]any) (any, string, int) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tunnels" {
			t.Fatalf("unexpected API request %s %s", r.Method, r.URL.Path)
		}
		owner, _ := requestLease(body)["owner_session_id"].(string)
		expires, _ := body["expires_at"].(string)
		value := temporaryCommandLease("prv_no_app_1", "machine_cli", owner, "local_lease", "http", "127.0.0.1:3000", "connecting")
		value["lease_deadline"], value["user_deadline"] = expires, expires
		return value, `"ptv1:tunnel:cHJ2X25vX2FwcF8x:1"`, http.StatusOK
	})
	defer apiServer.Close()
	runtimeDone := make(chan struct{})
	registry, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{MachineID: "machine_cli", RuntimeDone: runtimeDone})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler := &recordingOwnerLeaseHandler{}
	ownerManager, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{MachineID: "machine_cli", ControlToken: "control_secret", Registry: registry, TTL: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler.next = ownerManager
	ownerServer := httptest.NewServer(ownerHandler)
	defer ownerServer.Close()
	ownerClient, err := tunnellease.NewLocalOwnerSessionClient(ownerServer.URL, "control_secret", ownerServer.Client())
	if err != nil {
		t.Fatal(err)
	}
	apiClient := api.New(apiServer.URL, config.Credential{AccessToken: "test-token"}, apiServer.Client())
	carrier := &backgroundOwnerLeaseCarrier{productionOwnerLeaseCarrier: productionOwnerLeaseCarrier{ready: make(chan struct{}), owner: make(chan string, 1), originErr: errors.New("connection refused")}}
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return apiClient, nil }
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
		return carrier, nil
	}
	deps.owner = func() (*tunnellease.LocalOwnerSessionClient, error) { return ownerClient, nil }
	command := temporaryCommand()
	command.SetOut(io.Discard)
	var progress bytes.Buffer
	command.SetErr(&progress)
	command.SetArgs([]string{"3000", "--background", "--ttl", "30m"})
	if err := command.ExecuteContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps)); err != nil {
		t.Fatalf("temporary tunnel without a running app = %v", err)
	}
	if !strings.Contains(progress.String(), "Nothing answers on port 3000 yet; the address shows 'App not responding' until your app starts.") {
		t.Fatalf("missing the no-app line: %q", progress.String())
	}
	if ownerHandler.count(http.MethodPost) != 1 || ownerHandler.count(http.MethodDelete) != 0 {
		t.Fatalf("local owner lease calls = %v", ownerHandler.methods())
	}
}

func TestTemporaryForegroundProductionOwnerLeaseHeartbeatFailureCancels(t *testing.T) {
	apiServer := newTemporaryCommandServer(t, func(r *http.Request, body map[string]any) (any, string, int) {
		switch r.Method + " " + r.URL.Path {
		case http.MethodPost + " /v1/tunnels":
			owner := requestLease(body)["owner_session_id"].(string)
			return temporaryCommandLease("prv_owner_2", "machine_cli", owner, "local_lease", "http", "127.0.0.1:3000", "connecting"), `"ptv1:tunnel:cHJ2X293bmVyXzI:1"`, http.StatusOK
		case http.MethodDelete + " /v1/tunnels/prv_owner_2":
			value := temporaryCommandLease("prv_owner_2", "machine_cli", "session_unused", "local_lease", "http", "127.0.0.1:3000", "stopped")
			value["allocation_state"], value["edge_state"] = "released", "down"
			return value, `"ptv1:tunnel:cHJ2X293bmVyXzI:2"`, http.StatusOK
		case http.MethodGet + " /v1/tunnels/prv_owner_2": // was it made permanent?
			return nil, "", http.StatusNotFound
		default:
			t.Fatalf("unexpected API request %s %s", r.Method, r.URL.Path)
			return nil, "", http.StatusNotFound
		}
	})
	defer apiServer.Close()
	runtimeDone := make(chan struct{})
	registry, err := tunnellease.NewRuntimeOwnerSessionRegistry(tunnellease.RuntimeOwnerSessionRegistryConfig{MachineID: "machine_cli", RuntimeDone: runtimeDone})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler := &recordingOwnerLeaseHandler{}
	ownerManager, err := tunnellease.NewOwnerSessionLeaseManager(tunnellease.OwnerSessionLeaseManagerConfig{MachineID: "machine_cli", ControlToken: "control_secret", Registry: registry, TTL: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ownerHandler.next = ownerManager
	ownerServer := httptest.NewServer(ownerHandler)
	defer ownerServer.Close()
	baseTransport := ownerServer.Client().Transport
	failTransport := &failOwnerHeartbeatTransport{base: baseTransport}
	ownerClient, err := tunnellease.NewLocalOwnerSessionClient(ownerServer.URL, "control_secret", &http.Client{Transport: failTransport, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	apiClient := api.New(apiServer.URL, config.Credential{AccessToken: "test-token"}, apiServer.Client())
	carrier := &productionOwnerLeaseCarrier{ready: make(chan struct{}), owner: make(chan string, 1)}
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return apiClient, nil }
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
		return carrier, nil
	}
	deps.owner = func() (*tunnellease.LocalOwnerSessionClient, error) { return ownerClient, nil }
	command := temporaryCommand()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"3000"})
	started := make(chan error, 1)
	go func() {
		started <- command.ExecuteContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps))
	}()
	select {
	case <-carrier.ready:
	case <-time.After(30 * time.Second):
		t.Fatal("temporary tunnel did not become ready before heartbeat failure")
	}
	select {
	case err := <-started:
		if !errors.Is(err, ErrTemporaryOwnerSessionUnavailable) {
			t.Fatalf("heartbeat result = %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("heartbeat failure did not cancel temporary tunnel; calls=%v transport_puts=%d", ownerHandler.methods(), failTransport.putsCount())
	}
	if failTransport.putsCount() == 0 || ownerHandler.count(http.MethodDelete) != 1 {
		t.Fatalf("local owner lease calls = %v transport_puts=%d", ownerHandler.methods(), failTransport.putsCount())
	}
}

func TestTemporaryListAndStopUseCanonicalLeaseClient(t *testing.T) {
	server := newTemporaryCommandServer(t, func(r *http.Request, _ map[string]any) (any, string, int) {
		lease := temporaryCommandLease("prv_cli_2", "machine_cli", "session_cli", "foreground", "https", "localhost:8443", "ready")
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /v1/tunnels":
			if r.URL.Query().Get("limit") != "100" {
				t.Fatalf("list limit = %q", r.URL.Query().Get("limit"))
			}
			return map[string]any{"items": []any{lease}, "next_cursor": ""}, "", http.StatusOK
		case http.MethodGet + " /v1/tunnels/prv_cli_2":
			return lease, `"ptv1:tunnel:cHJ2X2NsaV8y:1"`, http.StatusOK
		case http.MethodDelete + " /v1/tunnels/prv_cli_2":
			lease["state"] = "stopped"
			lease["allocation_state"] = "released"
			lease["edge_state"] = "down"
			return lease, `"ptv1:tunnel:cHJ2X2NsaV8y:2"`, http.StatusOK
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
			return nil, "", http.StatusNotFound
		}
	})
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "test-token"}, server.Client())
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return client, nil }

	list := temporaryCommand()
	var listOutput bytes.Buffer
	list.SetOut(&listOutput)
	list.SetErr(io.Discard)
	list.SetArgs([]string{"list", "--json"})
	if err := list.ExecuteContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps)); err != nil {
		t.Fatal(err)
	}
	var page api.TunnelLeasePage
	if err := json.Unmarshal(listOutput.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0].ID != "prv_cli_2" {
		t.Fatalf("list output=%q page=%#v err=%v", listOutput.String(), page, err)
	}

	stop := temporaryCommand()
	var stopOutput bytes.Buffer
	stop.SetOut(&stopOutput)
	stop.SetErr(io.Discard)
	stop.SetArgs([]string{"stop", "prv_cli_2", "--json"})
	if err := stop.ExecuteContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps)); err != nil {
		t.Fatal(err)
	}
	var stopped api.TunnelLease
	if err := json.Unmarshal(stopOutput.Bytes(), &stopped); err != nil || stopped.State != "stopped" {
		t.Fatalf("stop output=%q lease=%#v err=%v", stopOutput.String(), stopped, err)
	}
}

// pb preview list shows active temporary tunnels; --all adds the ended ones the server keeps for 30 days; an explicit
// --state wins.
func TestTemporaryListShowsActiveUnlessAll(t *testing.T) {
	var states []string
	server := newTemporaryCommandServer(t, func(r *http.Request, _ map[string]any) (any, string, int) {
		if r.Method+" "+r.URL.Path != http.MethodGet+" /v1/tunnels" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		states = append(states, r.URL.Query().Get("state"))
		return map[string]any{"items": []any{}, "next_cursor": ""}, "", http.StatusOK
	})
	defer server.Close()
	client := api.New(server.URL, config.Credential{AccessToken: "test-token"}, server.Client())
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) { return client, nil }
	for _, args := range [][]string{{"list", "--json"}, {"list", "--all", "--json"}, {"list", "--state", "stopped", "--json"}} {
		list := temporaryCommand()
		list.SetOut(io.Discard)
		list.SetErr(io.Discard)
		list.SetArgs(args)
		if err := list.ExecuteContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps)); err != nil {
			t.Fatal(args, err)
		}
	}
	if strings.Join(states, ",") != "active,,stopped" {
		t.Fatalf("state filters = %q", states)
	}
}

type cliTemporaryCarrier struct {
	ready chan struct{}
	once  sync.Once
}

type productionOwnerLeaseCarrier struct {
	originErr error
	ready     chan struct{}
	owner     chan string
	once      sync.Once
}

type backgroundOwnerLeaseCarrier struct{ productionOwnerLeaseCarrier }

func (*backgroundOwnerLeaseCarrier) LeaseLifecycleOwnership() tunnellease.LeaseLifecycleOwnership {
	return tunnellease.LeaseLifecycleObserved
}

func (c *productionOwnerLeaseCarrier) CheckOrigin(context.Context, tunnellease.LeaseTarget) error {
	return c.originErr
}

func (*productionOwnerLeaseCarrier) NeedsOwnerSessionLease() bool { return true }

func (c *productionOwnerLeaseCarrier) Run(ctx context.Context, lease tunnellease.Lease, ready func(tunnellease.Lease) error) error {
	select {
	case c.owner <- lease.OwnerSessionID:
	default:
	}
	lease.State, lease.AllocationState, lease.EdgeState, lease.OriginState = "ready", "ready", "ready", "ready"
	if err := ready(lease); err != nil {
		return err
	}
	c.once.Do(func() { close(c.ready) })
	<-ctx.Done()
	return nil
}

func (*productionOwnerLeaseCarrier) Close(context.Context) error { return nil }

type recordingOwnerLeaseHandler struct {
	next     http.Handler
	mu       sync.Mutex
	requests []string
}

func (h *recordingOwnerLeaseHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.requests = append(h.requests, r.Method)
	h.mu.Unlock()
	h.next.ServeHTTP(w, r)
}

func (h *recordingOwnerLeaseHandler) count(method string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	count := 0
	for _, got := range h.requests {
		if got == method {
			count++
		}
	}
	return count
}

func (h *recordingOwnerLeaseHandler) methods() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.requests...)
}

type failOwnerHeartbeatTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	puts int
}

func (t *failOwnerHeartbeatTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPut {
		t.mu.Lock()
		t.puts++
		t.mu.Unlock()
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"code":"owner_session_lost"}}`)), Request: r}, nil
	}
	return t.base.RoundTrip(r)
}

func (t *failOwnerHeartbeatTransport) putsCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.puts
}

func (c *cliTemporaryCarrier) Run(ctx context.Context, lease tunnellease.Lease, ready func(tunnellease.Lease) error) error {
	lease.State, lease.AllocationState, lease.EdgeState, lease.OriginState = "ready", "ready", "ready", "ready"
	if err := ready(lease); err != nil {
		return err
	}
	c.once.Do(func() { close(c.ready) })
	<-ctx.Done()
	return nil
}

func (*cliTemporaryCarrier) Close(context.Context) error { return nil }

type lockedTemporaryWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedTemporaryWriter) Write(value []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(value)
}

func (w *lockedTemporaryWriter) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Len()
}

func (w *lockedTemporaryWriter) Bytes() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]byte(nil), w.buf.Bytes()...)
}

func (w *lockedTemporaryWriter) String() string {
	return string(w.Bytes())
}

func newTemporaryCommandServer(t *testing.T, handler func(*http.Request, map[string]any) (any, string, int)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Body != nil && r.ContentLength != 0 {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode %s %s request: %v", r.Method, r.URL.Path, err)
			}
		}
		data, etag, status := handler(r, body)
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels" {
			w.Header().Set("X-Paperboat-Operation-ID", "operation_tunnel_cli_1")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if data != nil {
			if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
				t.Errorf("encode response: %v", err)
			}
		}
	}))
}

// leaseDocument is a temporary tunnel in flat fields, as tests change them; on the wire it is the tunnel with its lease.
type leaseDocument map[string]any

func (d leaseDocument) MarshalJSON() ([]byte, error) {
	pick := func(names ...string) map[string]any {
		out := map[string]any{}
		for _, name := range names {
			if value, ok := d[name]; ok {
				out[name] = value
			}
		}
		return out
	}
	lease := pick("owner_session_id", "owner_session_kind", "last_renewed_at", "state", "allocation_state", "edge_state", "origin_state", "endpoint_state", "permanent")
	lease["deadline"], lease["route_id"] = d["lease_deadline"], tunnelv1.DefaultRouteID(d["id"].(string))
	out := pick("id", "account_id", "access_mode", "target", "created_at", "domains")
	maps.Copy(out, map[string]any{"schema": tunnelv1.Schema, "kind": tunnelv1.Kind, "name": cmp.Or(d["name"], any("quiet-river-7")), "desired_state": "active", "generation": 1,
		"stable_endpoint": d["endpoint"], "created_by_host_id": d["owner_machine_id"], "created_by_actor_id": d["actor_id"], "expires_at": d["user_deadline"],
		"updated_at": d["created_at"], "lease": lease, "etag": fmt.Sprintf(`"ptv1:tunnel:%s:1"`, base64.RawURLEncoding.EncodeToString([]byte(d["id"].(string))))})
	return json.Marshal(out)
}

// requestLease is the lease a create asks for.
func requestLease(body map[string]any) map[string]any {
	lease, _ := body["lease"].(map[string]any)
	return lease
}

func temporaryCommandLease(id, machine, session, ownerSessionKind, scheme, address, state string) leaseDocument {
	// Every response for a lease must preserve server-owned immutable timestamps.
	now := time.Date(2099, time.January, 2, 3, 4, 5, 0, time.UTC)
	return leaseDocument{
		"id": id, "account_id": "acct_cli", "actor_id": "actor_cli",
		"owner_machine_id": machine, "owner_session_id": session, "owner_session_kind": ownerSessionKind, "target": map[string]string{"scheme": scheme, "address": address},
		"access_mode": "public", "endpoint": "https://quiet-river-7.tunnel.example.test", "endpoint_state": "ready", "lease_deadline": now.Add(time.Hour),
		"state": state, "allocation_state": map[bool]string{true: "ready", false: "pending"}[state == "ready"], "edge_state": map[bool]string{true: "ready", false: "pending"}[state == "ready"],
		"origin_state": map[bool]string{true: "ready", false: "unknown"}[state == "ready"], "created_at": now, "last_renewed_at": now,
	}
}

func TestTeamAndPrivateAudienceFlagsAreMutuallyExclusive(t *testing.T) {
	for _, args := range [][]string{{"preview", "3000", "--team", "--private"}, {"tunnel", "create", "demo", "--port", "3000", "--team", "--private"}} {
		command := newRootCommand()
		command.SetArgs(args)
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "team") || !strings.Contains(err.Error(), "private") {
			t.Fatalf("args=%v error=%v", args, err)
		}
	}
}

func TestTemporaryDomainPollingReportsUnownedFailureAndRecovers(t *testing.T) {
	for _, firstResponse := range []struct {
		name       string
		status     int
		body       string
		wantOwned  bool
		wantStatus int
	}{
		{name: "response decode failure", status: http.StatusOK, body: "PRIVATE_POLL_RESPONSE_CANARY"},
		{name: "owned upstream failure", status: http.StatusServiceUnavailable, body: `{"error":{"code":"service_unavailable"}}`, wantOwned: true, wantStatus: http.StatusServiceUnavailable},
	} {
		t.Run(firstResponse.name, func(t *testing.T) {
			var mu sync.Mutex
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/tunnels/prv_domains" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				mu.Lock()
				requests++
				call := requests
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if call == 1 {
					w.WriteHeader(firstResponse.status)
					_, _ = io.WriteString(w, firstResponse.body)
					return
				}
				w.Header().Set("ETag", `"ptv1:tunnel:cHJ2X2RvbWFpbnM:1"`)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": temporaryDomainCommandLease(time.Now().UTC().Truncate(time.Second), "ready", "session_cli")})
			}))
			defer server.Close()

			reference := "support_01234567-89ab-4def-8123-456789abcdef"
			recorder := diagnostics.NewMemoryRecorder()
			ctx := diagnostics.WithRecorder(supportref.WithContext(context.Background(), reference), recorder)
			client := api.New(server.URL, config.Credential{AccessToken: "test-token"}, server.Client())
			var faults []errorreport.Fault
			restore := errorreport.InstallFaultObserver(func(_ context.Context, fault errorreport.Fault) {
				faults = append(faults, fault)
			})
			err := observeTemporaryDomainChanges(ctx, client, "prv_domains", []string{"app.example.com"}, func(api.TunnelDomain) error { return nil })
			restore()
			if err != nil {
				t.Fatalf("poll did not recover: %v", err)
			}
			mu.Lock()
			gotRequests := requests
			mu.Unlock()
			if gotRequests != 2 {
				t.Fatalf("poll requests = %d, want one failure and one recovery response", gotRequests)
			}
			if len(faults) != 1 {
				t.Fatalf("poll fault count = %d, want one (owned=%t)", len(faults), firstResponse.wantOwned)
			}
			if faults[0].SupportReference != reference {
				t.Fatalf("poll support reference = %q, want %q", faults[0].SupportReference, reference)
			}
			if firstResponse.wantOwned {
				if faults[0].HTTPStatus != firstResponse.wantStatus {
					t.Fatalf("owned HTTP fault status = %d, want %d", faults[0].HTTPStatus, firstResponse.wantStatus)
				}
			} else if faults[0].Operation != "preview" || faults[0].Code != "command_failed" {
				t.Fatalf("unowned poll fault = %+v", faults[0])
			}
			faultText := faults[0].Cause + faults[0].ErrorType + strings.Join(faults[0].ErrorChain, ",")
			if strings.Contains(faultText, "PRIVATE_POLL_RESPONSE_CANARY") {
				t.Fatalf("poll response leaked into fault projection: %+v", faults[0])
			}
			foundRecovery := false
			for _, event := range recorder.Recent() {
				if event.Category == "preview" && event.Code == "recovered" {
					foundRecovery = event.SupportReference == reference && event.Fields["operation"] == "preview"
				}
			}
			if !foundRecovery {
				t.Fatalf("temporary tunnel recovery event missing or uncorrelated: %+v", recorder.Recent())
			}
		})
	}
}

func TestTemporaryOwnerSessionMissingFileKeepsCauseWithoutPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", root)

	_, err := newProductionTemporaryOwnerSessionClient()
	if !errors.Is(err, ErrTemporaryOwnerSessionUnavailable) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing owner-session state error = %v, want stable sentinel and filesystem cause", err)
	}
	if err.Error() != ErrTemporaryOwnerSessionUnavailable.Error() || strings.Contains(err.Error(), root) {
		t.Fatalf("missing owner-session state exposed its path: %q", err.Error())
	}
}

type temporaryEarlyCloseCarrier struct {
	cliTemporaryCarrier
	closeErr   error
	closeCalls int
}

func (c *temporaryEarlyCloseCarrier) Close(context.Context) error {
	c.closeCalls++
	return c.closeErr
}

func TestTemporaryReadinessProgressFailureClosesCarrierAndKeepsCauses(t *testing.T) {
	progressErr := errors.New("PRIVATE_PROGRESS_WRITER_FAILURE")
	closeErr := errors.New("PRIVATE_CARRIER_CLOSE_FAILURE")
	carrier := &temporaryEarlyCloseCarrier{cliTemporaryCarrier: cliTemporaryCarrier{ready: make(chan struct{})}, closeErr: closeErr}
	deps := defaultTunnelDependencies()
	deps.client = func(*cobra.Command) (*api.Client, error) {
		return api.New("http://127.0.0.1", config.Credential{}, nil), nil
	}
	deps.machineID = func() (string, error) { return "machine_cli", nil }
	deps.carrier = func(context.Context, tunnellease.LeaseTarget, string, string) (tunnellease.Carrier, error) {
		return carrier, nil
	}

	command := temporaryCommand()
	command.SetContext(context.WithValue(context.Background(), tunnelDependenciesKey{}, deps))
	command.SetOut(io.Discard)
	command.SetErr(&temporaryDomainFailWriter{err: progressErr})
	err := runTemporaryWithDomains(command, tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, "", time.Minute, false, false, nil, nil)
	if !errors.Is(err, progressErr) || !errors.Is(err, closeErr) {
		t.Fatalf("progress failure = %v, want writer and carrier-close causes", err)
	}
	if carrier.closeCalls != 1 {
		t.Fatalf("carrier close count = %d, want one", carrier.closeCalls)
	}
	if strings.Contains(err.Error(), "PRIVATE_PROGRESS_WRITER_FAILURE") || strings.Contains(err.Error(), "PRIVATE_CARRIER_CLOSE_FAILURE") {
		t.Fatalf("temporary tunnel failure exposed private causes: %q", err.Error())
	}
}

func TestTemporaryLinkOpensAtTheTargetPath(t *testing.T) {
	target := tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000", Path: "/admin?x=1"}
	if got := temporaryLink("https://p.example.test/", target); got != "https://p.example.test/admin?x=1" {
		t.Fatalf("link = %q", got)
	}
	if got := temporaryLink("https://p.example.test/", tunnellease.LeaseTarget{}); got != "https://p.example.test/" {
		t.Fatalf("link without a path = %q", got)
	}
}

func TestFormatTemporaryTargetShowsTheHostHeader(t *testing.T) {
	if got := formatTemporaryTarget(tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000", HostHeader: "app.example.test"}); got != "http://127.0.0.1:3000 (Host: app.example.test)" {
		t.Fatalf("target with a host header = %q", got)
	}
	if got := formatTemporaryTarget(tunnellease.LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}); got != "http://127.0.0.1:3000" {
		t.Fatalf("plain target = %q", got)
	}
}

type temporaryCompletionSource []localapi.CompletionItem

func (s temporaryCompletionSource) Completions(context.Context) (localapi.CompletionSnapshot, error) {
	return localapi.CompletionSnapshot{Schema: localapi.CompletionSchemaV1, ObservedAt: time.Now().UTC(), Items: s}, nil
}

// pb preview stop <TAB> offered nothing: one server list call took ~1.7 s against a 200 ms completion deadline.
// It reads the daemon's cached live temporary tunnels instead and never calls the server.
func TestTemporaryStopCompletionReadsTheDaemonCache(t *testing.T) {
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
	if values, _ := temporaryStopCompletion(command, nil, "prv_cli"); len(values) != 1 || values[0] != "prv_cli_3\tready" {
		t.Fatalf("completion = %q", values)
	}
}
