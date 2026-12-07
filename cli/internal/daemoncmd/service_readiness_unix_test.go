//go:build darwin || linux

package daemoncmd

import (
	"bytes"
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func readinessSnapshot(generation uint64, state string) localapi.Snapshot {
	return localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: generation, ObservedAt: time.Now().UTC(), DaemonState: state, DaemonVersion: "test", Machines: []localapi.MachineStatus{}}
}
func startReadinessServer(t *testing.T, initial localapi.Snapshot) (*localapi.SnapshotStore, localapi.Paths) {
	t.Helper()
	directory, err := os.MkdirTemp("/tmp", "pb-ready-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "api.sock")
	store, err := localapi.NewSnapshotStore(&initial)
	if err != nil {
		t.Fatal(err)
	}
	// Wait for the server's Listening event: the socket file exists from bind, before listen, and a dial in
	// that window is refused (issue #135).
	listening := make(chan struct{})
	server, err := localapi.NewServer(localapi.ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: store, Listening: func() { close(listening) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-listening:
	case serveErr := <-done:
		t.Fatalf("local API failed: %v", serveErr)
	}
	return store, localapi.Paths{SocketPath: socket}
}
func TestWaitDaemonReadyObservesStartingToReadySnapshot(t *testing.T) {
	store, paths := startReadinessServer(t, readinessSnapshot(1, "starting"))
	old := servicePaths
	t.Cleanup(func() { servicePaths = old })
	servicePaths = func() (localapi.Paths, error) { return paths, nil }
	go func() { time.Sleep(30 * time.Millisecond); _, _ = store.Publish(readinessSnapshot(2, "ready")) }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := waitDaemonReady(ctx); err != nil {
		t.Fatal(err)
	}
}
func TestWaitDaemonReadyReportsLastStateOnCancellation(t *testing.T) {
	_, paths := startReadinessServer(t, readinessSnapshot(1, "degraded"))
	old := servicePaths
	t.Cleanup(func() { servicePaths = old })
	servicePaths = func() (localapi.Paths, error) { return paths, nil }
	// The first status poll must complete before the deadline for a last state to exist.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := waitDaemonReady(ctx)
	if err == nil || !strings.Contains(err.Error(), `last state was "degraded"`) || !strings.Contains(err.Error(), "run pb status and retry") {
		t.Fatalf("readiness error=%v", err)
	}
}

// a test VM, 2026-11-09: a restart onto a degraded daemon printed "The operation timed out"; it now names the daemon's own
// health item, and the deadline is not part of the error.
func TestWaitDaemonReadyReportsTheDegradedDaemonHealth(t *testing.T) {
	snapshot := readinessSnapshot(1, "degraded")
	snapshot.Health = []localapi.HealthItem{{Code: "local_access_unavailable", Severity: "error", Title: "Local machine access is unavailable: the guard connect step failed (connection_refused)", Recovery: "Check Paperboat local access settings and repair the installation", ETag: "local_access_unavailable"}}
	_, paths := startReadinessServer(t, snapshot)
	old := servicePaths
	t.Cleanup(func() { servicePaths = old })
	servicePaths = func() (localapi.Paths, error) { return paths, nil }
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	err := waitDaemonReady(ctx)
	var degraded *DaemonDegraded
	if !errors.As(err, &degraded) || degraded.State != "degraded" || !strings.Contains(err.Error(), "the guard connect step failed") || !strings.Contains(err.Error(), "repair the installation") || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("readiness error=%v", err)
	}
}

func TestWaitDaemonReadyRetainsSocketFailureAndRecovers(t *testing.T) {
	old := servicePaths
	t.Cleanup(func() { servicePaths = old })
	missing := filepath.Join(shorttemp.Dir(t), "PRIVATE_READINESS_SOCKET")
	servicePaths = func() (localapi.Paths, error) { return localapi.Paths{SocketPath: missing}, nil }
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := waitDaemonReady(ctx)
	var socketFailure *net.OpError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &socketFailure) {
		t.Fatal("readiness discarded original socket failure or deadline")
	}
	if strings.Contains(err.Error(), "PRIVATE_READINESS_SOCKET") {
		t.Fatal("readiness error exposed private socket path")
	}
	_, paths := startReadinessServer(t, readinessSnapshot(1, "ready"))
	servicePaths = func() (localapi.Paths, error) { return paths, nil }
	healthy, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := waitDaemonReady(healthy); err != nil {
		t.Fatal("fresh ready daemon did not recover")
	}
}

// The command must fail when its actual IPC response cannot reach stdout.
type resolveOutputFailure struct{}

func (resolveOutputFailure) Write([]byte) (int, error) { return 0, syscall.EIO }

func TestResolveCommandOutputFailureAndRecovery(t *testing.T) {
	directory, err := os.MkdirTemp("", "pb-rpc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "rpc.sock")
	t.Setenv("PAPERBOAT_DAEMON_SOCK", socket)
	signInTestAccount(t, "user_test")
	listener, err := daemonrpc.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	backend := daemonrpc.NewLiveDaemonBackend("test")
	backend.SetAccount("user_test", "tester@example.test")
	backend.ApplyPeerUpdates([]*daemonrpc.PeerUpdate{{PeerId: "machine", Alias: "office", Approved: true, Online: true, AssignedIp: "127.100.0.2"}}, 1, nil)
	server := daemonrpc.NewServer(backend)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); <-done })
	command := ResolveCommand()
	command.SetContext(t.Context())
	command.SetArgs([]string{"office"})
	command.SetOut(resolveOutputFailure{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); !errors.Is(err, syscall.EIO) {
		t.Fatal("resolve command lost stdout failure")
	}
	var output bytes.Buffer
	command = ResolveCommand()
	command.SetContext(t.Context())
	command.SetArgs([]string{"office"})
	command.SetOut(&output)
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err != nil || !strings.Contains(output.String(), "127.100.0.2") {
		t.Fatal("fresh IPC resolve did not recover", err)
	}
}

// signInTestAccount gives the default CLI config a signed-in profile for the account.
func signInTestAccount(t *testing.T, accountID string) {
	t.Helper()
	dir := shorttemp.Dir(t)
	configPath := filepath.Join(dir, "config.json")
	profileDir := filepath.Join(dir, "credentials")
	server := "https://control.example.test"
	configJSON := `{"server_url":"` + server + `","auth":{"allow_file_fallback":true,"profile_dir":"` + profileDir + `"}}`
	if err := os.WriteFile(configPath, []byte(configJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.EnvConfigPath, configPath)
	store := config.ProfileStore{Path: profileDir, Secrets: config.FileSecretStore{Dir: filepath.Join(profileDir, "secrets")}}
	expires := time.Now().Add(time.Hour)
	profile := config.Profile{Issuer: server, CLIClientSessionID: "cls_test", Account: config.Account{ID: accountID}, AccessExpiresAt: expires}
	if err := store.Save(profile, config.Credential{AccessToken: "token", RefreshToken: "refresh", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
}

func TestResolveRefusesAnotherAccountsSession(t *testing.T) {
	directory, err := os.MkdirTemp("", "pb-rpc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "rpc.sock")
	t.Setenv("PAPERBOAT_DAEMON_SOCK", socket)
	signInTestAccount(t, "user_visitor")
	listener, err := daemonrpc.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	backend := daemonrpc.NewLiveDaemonBackend("test")
	backend.SetAccount("user_owner", "owner@example.test")
	backend.ApplyPeerUpdates([]*daemonrpc.PeerUpdate{{PeerId: "machine", Alias: "office", Approved: true, Online: true, AssignedIp: "127.100.0.2"}}, 1, nil)
	server := daemonrpc.NewServer(backend)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); <-done })
	command := ResolveCommand()
	command.SetContext(t.Context())
	command.SetArgs([]string{"office"})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	var mismatch ErrDaemonAccountMismatch
	if err := command.Execute(); !errors.As(err, &mismatch) || !strings.Contains(mismatch.Message, "owner@example.test") {
		t.Fatalf("another account's resolve was served: %v", err)
	}
}
