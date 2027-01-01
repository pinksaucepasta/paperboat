package tunnel

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/process"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// A real host in this process, over an in-memory wire: what these tests attach terminals and commands to.

type execCanaryClock struct{ now time.Time }

func (c execCanaryClock) Now() time.Time { return c.now }

type execCanaryWire struct {
	clientToServer chan execMessage
	serverToClient chan execMessage
	done           chan struct{}
	closeOnce      sync.Once
}

func newExecCanaryWire() *execCanaryWire {
	return &execCanaryWire{clientToServer: make(chan execMessage, 32), serverToClient: make(chan execMessage, 32), done: make(chan struct{})}
}

func (w *execCanaryWire) Read([]byte) (int, error) {
	return 0, errors.New("application framing required")
}

func (w *execCanaryWire) Write(value []byte) (int, error) { return len(value), nil }

func (w *execCanaryWire) Close() error {
	w.closeOnce.Do(func() { close(w.done) })
	return nil
}

func (w *execCanaryWire) ReadMessage(ctx context.Context) (helperMessageType, []byte, error) {
	select {
	case message := <-w.serverToClient:
		return message.kind, message.data, nil
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case <-w.done:
		return 0, nil, io.EOF
	}
}

func (w *execCanaryWire) WriteMessage(ctx context.Context, kind helperMessageType, data []byte) error {
	select {
	case w.clientToServer <- execMessage{kind: kind, data: append([]byte(nil), data...)}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-w.done:
		return io.ErrClosedPipe
	}
}

func (w *execCanaryWire) ReadApplication() (protocol.Frame, []byte, error) {
	select {
	case message := <-w.clientToServer:
		if message.kind == helperBinaryMessage {
			return protocol.Frame{}, message.data, nil
		}
		var frame protocol.Frame
		if message.kind != helperStructuredMessage || json.Unmarshal(message.data, &frame) != nil {
			return protocol.Frame{}, nil, errors.New("invalid canary client frame")
		}
		return frame, nil, nil
	case <-w.done:
		return protocol.Frame{}, nil, io.EOF
	}
}

func (w *execCanaryWire) WriteStructured(frame protocol.Frame) error {
	encoded, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	return w.sendServer(execMessage{kind: helperStructuredMessage, data: encoded})
}

func (w *execCanaryWire) WriteBinary(frame protocol.BinaryFrame) error {
	return w.WriteTerminalOutput(1, frame)
}

func (w *execCanaryWire) WriteTerminalOutput(streamID uint32, frame protocol.BinaryFrame) error {
	encoded, err := protocol.EncodeTerminalOutputGated(protocol.TerminalOutputFrame{Channel: frame.Channel, StreamID: streamID, StartSequence: frame.StartSequence, Data: frame.Data}, nil, nil)
	if err != nil {
		return err
	}
	return w.sendServer(execMessage{kind: helperBinaryMessage, data: encoded})
}

func (w *execCanaryWire) sendServer(message execMessage) error {
	select {
	case w.serverToClient <- message:
		return nil
	case <-w.done:
		return io.ErrClosedPipe
	}
}

func signExecCanaryCredential(t *testing.T, keyID string, private ed25519.PrivateKey, claims auth.Claims) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "EdDSA", "kid": keyID, "typ": "paperboat-credential+jwt"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	return signed + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, []byte(signed)))
}

// staticTestKeys is a KeySource over a fixed key map.
type staticTestKeys struct{ keys map[string]ed25519.PublicKey }

func (s staticTestKeys) Lookup(_ context.Context, keyID string) (ed25519.PublicKey, bool, error) {
	key, ok := s.keys[keyID]
	return append(ed25519.PublicKey(nil), key...), ok, nil
}

func (staticTestKeys) Refresh(context.Context) error { return nil }

// newTestAuthorizerFactory builds the server authorizer factory the way
// production does (NewCredentialAuthorizer over a credential verifier).
func newTestAuthorizerFactory(t *testing.T, issuer, environmentID, machineID, helperID string, keys map[string]ed25519.PublicKey, clock auth.Clock) server.AuthorizerFactory {
	t.Helper()
	factory, err := hostruntime.NewCredentialAuthorizer(hostruntime.CredentialAuthConfig{
		Issuer: issuer, EnvironmentID: environmentID, MachineID: machineID, HelperID: helperID,
		Verifier: auth.Verifier{Keys: staticTestKeys{keys: keys}, Clock: clock, ClockSkew: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	return factory
}

// attachReplayTerminal serves one wire from host and returns the attached client end.
func attachReplayTerminal(t *testing.T, host *server.Server, authorizer server.Authorizer, target *resolver.TerminalTarget, wire interface {
	server.Connection
	helperMessageConnection
}) *helperTerminalConn {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); _ = host.ServeAuthenticated(wire, authorizer) }()
	t.Cleanup(func() {
		_ = wire.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("terminal server did not join")
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := helperHandshake(ctx, wire); err != nil {
		t.Fatal(err)
	}
	connection, err := newInitializedHelperTerminalConn(ctx, wire, target, 16)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return connection
}

func terminalReadUntil(t *testing.T, connection io.ReadCloser, marker []byte) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		var output []byte
		buffer := make([]byte, 4096)
		for len(output) < 256<<10 {
			n, err := connection.Read(buffer)
			output = append(output, buffer[:n]...)
			if bytes.Contains(output, marker) {
				done <- nil
				return
			}
			if err != nil {
				done <- err
				return
			}
		}
		done <- io.ErrShortBuffer
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("terminal fixture output unavailable: %v", err)
		}
	case <-time.After(10 * time.Second):
		_ = connection.Close()
		<-done
		t.Fatal("admitted terminal did not restore its retained fixture output")
	}
}

func terminalReplayHost(t *testing.T) (*server.Server, server.Authorizer, *session.Manager, resolver.TerminalTarget) {
	t.Helper()
	root := shorttemp.Dir(t)
	adapter, err := pty.NewShellAdapter(root)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := session.NewManager(session.ManagerConfig{Launch: func(command pty.Command) (session.PTYProcess, error) { return adapter.Start(command) }, MaxSessions: 2})
	if err != nil {
		t.Fatal(err)
	}
	shell, environment := "/bin/sh", []string{"HOME=" + root, "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	if runtime.GOOS == "windows" {
		shell = os.Getenv("ComSpec")
		if environment, err = process.BaseEnvironment(shell); err != nil {
			t.Fatal(err)
		}
	}
	if shell, err = filepath.EvalSymlinks(shell); err != nil {
		t.Fatal(err)
	}
	launcher, err := process.NewShellLauncher(shell, environment, sessions)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := server.NewDispatcher(server.DispatcherConfig{Sessions: sessions, SessionLauncher: launcher, Health: health.New("replay", []string{"terminal.v1", "health.v1"}, nil), WorkspaceRoot: root, Random: rand.Reader})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	claims := auth.Claims{Issuer: "https://control.example.test", Audience: "paperboat-machine", Subject: "owner", JTI: "jti_replay", IssuedAt: now.Add(-time.Second).Unix(), ExpiresAt: now.Add(time.Minute).Unix(), Scope: []string{"terminal:operate"}, CredentialClass: "terminal_operation", EnvironmentID: "environment_replay", MachineID: "machine_replay", HelperID: "helper_replay", UserID: "owner", CLIClientSessionID: "cli_replay", SessionID: "ses_replay"}
	factory := newTestAuthorizerFactory(t, claims.Issuer, claims.EnvironmentID, claims.MachineID, claims.HelperID, map[string]ed25519.PublicKey{"key_replay": public}, execCanaryClock{now})
	token := signExecCanaryCredential(t, "key_replay", private, claims)
	authorizer, err := factory(token)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := operation.NewJournal(32)
	if err != nil {
		t.Fatal(err)
	}
	host, err := server.New(server.Config{Negotiator: protocol.Negotiator{Available: map[string]bool{"terminal.v1": true, "health.v1": true}}, Journal: journal, Authorizer: authorizer, Handler: dispatcher, MaxConcurrent: 4, HeartbeatInterval: time.Hour, MutationDeadline: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = host.Shutdown(ctx)
		_ = sessions.Shutdown(ctx)
	})
	return host, authorizer, sessions, resolver.TerminalTarget{SessionID: claims.SessionID, CWD: root, Cols: 80, Rows: 24, ReplayHistory: true}
}
