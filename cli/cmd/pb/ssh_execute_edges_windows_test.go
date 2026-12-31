//go:build windows

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

// testPeer is a recording peerApplicationTunnel. DialSSH is synchronous on the caller's goroutine in
// every path exercised here, so its counters need no lock.
type testPeer struct {
	dialSSHCalls int
	info         resolver.ConnectInfo
	operationID  string
	conn         tunnel.Conn
	err          error
}

func (p *testPeer) Dial(context.Context, resolver.ConnectInfo) (tunnel.Conn, error) {
	return nil, errors.New("covr3win01: Dial is not expected")
}

func (p *testPeer) DialExec(context.Context, resolver.ConnectInfo, tunnel.ExecRequest) (tunnel.ExecConn, error) {
	return nil, errors.New("covr3win01: DialExec is not expected")
}

func (p *testPeer) DialSSH(_ context.Context, info resolver.ConnectInfo, operationID string) (tunnel.Conn, error) {
	p.dialSSHCalls++
	p.info = info
	p.operationID = operationID
	return p.conn, p.err
}

// testConn is a tunnel.Conn that deliberately does not implement
// managedssh.LoopbackSSHStream (no CloseWrite), so the out-of-process path in
// executeManagedSSH must refuse it rather than hand it to native OpenSSH.
type testConn struct {
	closed bool
}

func (c *testConn) Read([]byte) (int, error)    { return 0, io.EOF }
func (c *testConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *testConn) Close() error                { c.closed = true; return nil }
func (c *testConn) Resize(uint16, uint16) error { return nil }
func (c *testConn) Wait() (int, error)          { return 0, nil }

var (
	_ peerApplicationTunnel = (*testPeer)(nil)
	_ tunnel.Conn           = (*testConn)(nil)
)

// rejectingClient answers every request 500 and counts calls: a path that must stop before the server fails
// on the count.
func rejectingClient(t *testing.T) (*api.Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "covr3win01_unexpected", "message": "unexpected call"}})
	}))
	t.Cleanup(server.Close)
	return api.New(server.URL, config.Credential{AccessToken: "covr3win01-token"}, server.Client()), &calls
}

// fixtureSshContext wires buildDeps to return deps carrying peer and disables the local daemon check;
// the existing withWindowsSSHDependencies helper installs the seam.
func fixtureSshContext(t *testing.T, peer peerApplicationTunnel) *command.Context {
	t.Helper()
	set := flag.NewFlagSet("covr3win01-ssh", flag.ContinueOnError)
	ctx := command.NewContext(set, strings.NewReader(""))
	ctx.Context = withWindowsSSHDependencies(t.Context(), func(d *windowsSSHDependencies) {
		d.buildDeps = func(*command.Context) (*deps, error) {
			return &deps{cfg: &config.Config{}, peerApplications: peer}, nil
		}
		d.requireDaemon = func(context.Context, *config.Config) error { return nil }
	})
	return ctx
}

func testCobraCommand(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	return cmd
}

func hostKey(t *testing.T) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

func fixtureMachine(hostKeys []string) api.UserMachine {
	return api.UserMachine{
		ID:                     "covr3win01-machine-id",
		EnvironmentID:          "covr3win01-environment-id",
		Alias:                  "covr3win01-machine",
		State:                  "ready",
		WorkspaceRoot:          "C:\\covr3win01-workspace",
		Platform:               "windows",
		InstallationGeneration: 7,
		SSHUser:                "covr3win01-os-user",
		SSHPort:                2222,
		SSHHostKeys:            hostKeys,
	}
}

func testTarget() api.ManagedSSHTarget {
	return api.ManagedSSHTarget{MachineID: "covr3win01-machine-id", MachineGeneration: 7, OSUser: "covr3win01-os-user", Port: 2222}
}

// Unmanaged: no certificate is ensured, and preset SSHHostKeys mean writeWindowsSSHKnownHosts needs no server.
func testDestination() managedssh.Destination {
	return managedssh.Destination{
		AliasDomain: "machines.example.test",
		Alias:       "covr3win01-machine",
		Host:        "covr3win01-machine.machines.example.test",
		Port:        2222,
		User:        "covr3win01-os-user",
		Managed:     false,
		Platform:    "windows",
	}
}

// Without a peer transport there is nothing to dial through: executeManagedSSH must refuse by name before any
// host-key request or dial.
func TestExecuteManagedSSHNoPeerTransportRefusesBeforeDial(t *testing.T) {
	client, calls := rejectingClient(t)

	err := executeManagedSSH(testCobraCommand(t), fixtureSshContext(t, nil), client, fixtureMachine(nil), testTarget(), testDestination(), []string{"hostname"}, true, nil)

	if err == nil || err.Error() != "Paperboat peer transport is unavailable" {
		t.Fatalf("err = %v, want %q", err, "Paperboat peer transport is unavailable")
	}
	if calls.Load() != 0 {
		t.Fatalf("server calls = %d, want 0 (the refusal precedes any host-key request)", calls.Load())
	}
}

// A NUL in the in-process remote command is an invocation error, and neither the server nor the dial may be touched.
func TestExecuteManagedSSHInvalidRemoteCommandRefusesBeforeDial(t *testing.T) {
	client, calls := rejectingClient(t)
	peer := &testPeer{}

	err := executeManagedSSH(testCobraCommand(t), fixtureSshContext(t, peer), client, fixtureMachine(nil), testTarget(), testDestination(), []string{"bad\x00argument"}, true, nil)

	var usage usageError
	if !errors.As(err, &usage) {
		t.Fatalf("err = %v (%T), want a usageError from invocationError", err, err)
	}
	if cause := usage.Unwrap(); cause == nil || cause.Error() != "SSH command contains an invalid argument" {
		t.Fatalf("usage cause = %v, want %q", cause, "SSH command contains an invalid argument")
	}
	if peer.dialSSHCalls != 0 {
		t.Fatalf("DialSSH calls = %d, want 0", peer.dialSSHCalls)
	}
	if calls.Load() != 0 {
		t.Fatalf("server calls = %d, want 0 (validation precedes the host-key request)", calls.Load())
	}
}

// On the out-of-process path a DialSSH failure is the result, propagated unchanged, with the dial carrying this
// machine's identity and a fresh operation ID.
func TestExecuteManagedSSHDialErrorPropagates(t *testing.T) {
	client, calls := rejectingClient(t)
	sentinel := errors.New("covr3win01 dial sentinel")
	peer := &testPeer{err: sentinel}
	machine := fixtureMachine([]string{hostKey(t)})

	err := executeManagedSSH(testCobraCommand(t), fixtureSshContext(t, peer), client, machine, testTarget(), testDestination(), nil, false, nil)

	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the DialSSH sentinel %v", err, sentinel)
	}
	if peer.dialSSHCalls != 1 {
		t.Fatalf("DialSSH calls = %d, want 1", peer.dialSSHCalls)
	}
	if peer.info.MachineID != machine.ID || peer.info.MachineGeneration != 7 {
		t.Fatalf("DialSSH info = machine %q generation %d, want %q generation 7", peer.info.MachineID, peer.info.MachineGeneration, machine.ID)
	}
	if !strings.HasPrefix(peer.operationID, "operation_") {
		t.Fatalf("DialSSH operationID = %q, want an operation_ ID", peer.operationID)
	}
	if calls.Load() != 0 {
		t.Fatalf("server calls = %d, want 0 (preset host keys, unmanaged destination)", calls.Load())
	}
}

// Native OpenSSH on Windows needs CloseWrite to half-close stdin at EOF; a conn without it must be refused with
// tunnel.ErrInputEOFUnsupported and closed, never handed to the loopback executor.
func TestExecuteManagedSSHConnWithoutCloseWriteRefusedAndClosed(t *testing.T) {
	client, calls := rejectingClient(t)
	conn := &testConn{}
	peer := &testPeer{conn: conn}
	machine := fixtureMachine([]string{hostKey(t)})

	err := executeManagedSSH(testCobraCommand(t), fixtureSshContext(t, peer), client, machine, testTarget(), testDestination(), nil, false, nil)

	if !errors.Is(err, tunnel.ErrInputEOFUnsupported) {
		t.Fatalf("err = %v, want tunnel.ErrInputEOFUnsupported", err)
	}
	if !conn.closed {
		t.Fatal("connection was not closed when refused for lacking CloseWrite")
	}
	if peer.dialSSHCalls != 1 {
		t.Fatalf("DialSSH calls = %d, want 1", peer.dialSSHCalls)
	}
	if calls.Load() != 0 {
		t.Fatalf("server calls = %d, want 0 (preset host keys, unmanaged destination)", calls.Load())
	}
}
