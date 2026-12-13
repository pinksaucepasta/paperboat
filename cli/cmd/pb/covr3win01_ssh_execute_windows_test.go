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

// covR3win01Peer is a recording peerApplicationTunnel. DialSSH is synchronous on the caller's goroutine in
// every path exercised here, so its counters need no lock.
type covR3win01Peer struct {
	dialSSHCalls int
	info         resolver.ConnectInfo
	operationID  string
	conn         tunnel.Conn
	err          error
}

func (p *covR3win01Peer) Dial(context.Context, resolver.ConnectInfo) (tunnel.Conn, error) {
	return nil, errors.New("covr3win01: Dial is not expected")
}

func (p *covR3win01Peer) DialExec(context.Context, resolver.ConnectInfo, tunnel.ExecRequest) (tunnel.ExecConn, error) {
	return nil, errors.New("covr3win01: DialExec is not expected")
}

func (p *covR3win01Peer) DialSSH(_ context.Context, info resolver.ConnectInfo, operationID string) (tunnel.Conn, error) {
	p.dialSSHCalls++
	p.info = info
	p.operationID = operationID
	return p.conn, p.err
}

// covR3win01Conn is a tunnel.Conn that deliberately does not implement
// managedssh.LoopbackSSHStream (no CloseWrite), so the out-of-process path in
// executeManagedSSH must refuse it rather than hand it to native OpenSSH.
type covR3win01Conn struct {
	closed bool
}

func (c *covR3win01Conn) Read([]byte) (int, error)    { return 0, io.EOF }
func (c *covR3win01Conn) Write(p []byte) (int, error) { return len(p), nil }
func (c *covR3win01Conn) Close() error                { c.closed = true; return nil }
func (c *covR3win01Conn) Resize(uint16, uint16) error { return nil }
func (c *covR3win01Conn) Wait() (int, error)          { return 0, nil }

var (
	_ peerApplicationTunnel = (*covR3win01Peer)(nil)
	_ tunnel.Conn           = (*covR3win01Conn)(nil)
)

// covR3win01RejectingClient answers every request 500 and counts calls (pattern from
// covr2ssh_execute_unix_test.go): a path that must stop before the server fails on the count.
func covR3win01RejectingClient(t *testing.T) (*api.Client, *atomic.Int32) {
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

// covR3win01SSHContext wires buildDeps to return deps carrying peer and disables the local daemon check;
// the existing withWindowsSSHDependencies helper installs the seam.
func covR3win01SSHContext(t *testing.T, peer peerApplicationTunnel) *command.Context {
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

func covR3win01CobraCommand(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	return cmd
}

func covR3win01HostKey(t *testing.T) string {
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

func covR3win01Machine(hostKeys []string) api.UserMachine {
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

func covR3win01Target() api.ManagedSSHTarget {
	return api.ManagedSSHTarget{MachineID: "covr3win01-machine-id", MachineGeneration: 7, OSUser: "covr3win01-os-user", Port: 2222}
}

// Unmanaged: no certificate is ensured, and preset SSHHostKeys mean writeWindowsSSHKnownHosts needs no server.
func covR3win01Destination() managedssh.Destination {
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

// Without a peer transport there is nothing to dial through: executeManagedSSH must refuse by name before
// any host-key request or dial.
// Mutation: deleting the nil-peer guard at ssh_execute_windows.go:52-54 proceeds to the in-process
// host-key request (rejecting server count > 0, different error) and would panic on the nil DialSSH.
func TestCovR3Win01ExecuteManagedSSHNoPeerTransportRefusesBeforeDial(t *testing.T) {
	client, calls := covR3win01RejectingClient(t)

	err := executeManagedSSH(covR3win01CobraCommand(t), covR3win01SSHContext(t, nil), client, covR3win01Machine(nil), covR3win01Target(), covR3win01Destination(), []string{"hostname"}, true, nil)

	if err == nil || err.Error() != "Paperboat peer transport is unavailable" {
		t.Fatalf("err = %v, want %q", err, "Paperboat peer transport is unavailable")
	}
	if calls.Load() != 0 {
		t.Fatalf("server calls = %d, want 0 (the refusal precedes any host-key request)", calls.Load())
	}
}

// A NUL in the in-process remote command is an invocation error, and neither the server nor the dial may be
// touched: the command is validated first (ssh_execute_windows.go:61-66).
// Mutation: returning the raw error instead of invocationError at :65 fails the usageError assert; dropping
// the NUL check in windowsSSHRemoteCommand (:192) proceeds to the host-key request (server count > 0).
func TestCovR3Win01ExecuteManagedSSHInvalidRemoteCommandRefusesBeforeDial(t *testing.T) {
	client, calls := covR3win01RejectingClient(t)
	peer := &covR3win01Peer{}

	err := executeManagedSSH(covR3win01CobraCommand(t), covR3win01SSHContext(t, peer), client, covR3win01Machine(nil), covR3win01Target(), covR3win01Destination(), []string{"bad\x00argument"}, true, nil)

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

// On the out-of-process path a DialSSH failure is the result, propagated unchanged, with the dial carrying
// this machine's identity and a fresh operation ID (ssh_execute_windows.go:100-106).
// Mutation: swallowing or replacing the DialSSH error at :103-106 fails errors.Is; wiring the wrong machine
// into sshConnectInfo at :101 fails the recorded ConnectInfo asserts.
func TestCovR3Win01ExecuteManagedSSHDialErrorPropagates(t *testing.T) {
	client, calls := covR3win01RejectingClient(t)
	sentinel := errors.New("covr3win01 dial sentinel")
	peer := &covR3win01Peer{err: sentinel}
	machine := covR3win01Machine([]string{covR3win01HostKey(t)})

	err := executeManagedSSH(covR3win01CobraCommand(t), covR3win01SSHContext(t, peer), client, machine, covR3win01Target(), covR3win01Destination(), nil, false, nil)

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

// Native OpenSSH on Windows needs CloseWrite to half-close stdin at EOF; a conn without it must be refused
// with tunnel.ErrInputEOFUnsupported and closed, never handed to the loopback executor
// (ssh_execute_windows.go:129-133).
// Mutation: dropping the LoopbackSSHStream assertion at :129-133 proceeds into the OpenSSH executor with a
// different error; dropping _ = connection.Close() at :131 leaves closed == false.
func TestCovR3Win01ExecuteManagedSSHConnWithoutCloseWriteRefusedAndClosed(t *testing.T) {
	client, calls := covR3win01RejectingClient(t)
	conn := &covR3win01Conn{}
	peer := &covR3win01Peer{conn: conn}
	machine := covR3win01Machine([]string{covR3win01HostKey(t)})

	err := executeManagedSSH(covR3win01CobraCommand(t), covR3win01SSHContext(t, peer), client, machine, covR3win01Target(), covR3win01Destination(), nil, false, nil)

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
