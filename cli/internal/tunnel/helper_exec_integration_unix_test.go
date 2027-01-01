//go:build darwin || linux

package tunnel

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/process"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

type execCanaryLauncher struct{}

func (execCanaryLauncher) Launch(context.Context, process.LaunchRequest) (session.Snapshot, error) {
	return session.Snapshot{}, errors.New("terminal launch is unavailable in exec canary")
}

func TestExecApplicationProtocolCanary(t *testing.T) {
	root := shorttemp.Dir(t)
	now := time.Now().UTC().Truncate(time.Second)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const operationID = "operation_exec_canary"
	claims := auth.Claims{
		Issuer: "https://paperboat.test", Audience: "paperboat-machine", Subject: "user_canary", JTI: "jti_exec_canary",
		IssuedAt: now.Add(-time.Second).Unix(), ExpiresAt: now.Add(2 * time.Minute).Unix(), Scope: []string{"exec:operate"}, CredentialClass: "exec_operation",
		EnvironmentID: "env_canary", UserID: "user_canary", CLIClientSessionID: "cli_canary", HelperID: "helper_canary", MachineID: "machine_canary", OperationID: operationID,
	}
	token := signExecCanaryCredential(t, "key_canary", private, claims)
	authorizers := newTestAuthorizerFactory(t, claims.Issuer, claims.EnvironmentID, claims.MachineID, claims.HelperID, map[string]ed25519.PublicKey{"key_canary": public}, execCanaryClock{now})
	authorizer, err := authorizers(token)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := session.NewManager(session.ManagerConfig{Launch: func(pty.Command) (session.PTYProcess, error) { return nil, errors.New("terminal unavailable") }, MaxSessions: 1})
	if err != nil {
		t.Fatal(err)
	}
	executions, err := execprocess.NewPersistent(context.Background(), execprocess.Config{WorkspaceRoot: root, BaseEnvironment: []string{"PATH=/usr/bin:/bin", "LANG=C"}, MaximumActive: 2, ReplayBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if execution, err := executions.Get(operationID); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = execution.Cancel(ctx)
		}
	})
	readiness := health.New("canary", []string{"terminal.v1", "health.v1", "exec.v1"}, nil)
	dispatcher, err := server.NewDispatcher(server.DispatcherConfig{Sessions: sessions, Health: readiness, SessionLauncher: execCanaryLauncher{}, WorkspaceRoot: root, Random: bytes.NewReader(bytes.Repeat([]byte{1}, 256)), Exec: executions})
	if err != nil {
		t.Fatal(err)
	}
	journal, err := operation.NewJournal(32)
	if err != nil {
		t.Fatal(err)
	}
	host, err := server.New(server.Config{Negotiator: protocol.Negotiator{Available: map[string]bool{"terminal.v1": true, "health.v1": true, "exec.v1": true}}, Journal: journal, Authorizer: authorizer, Handler: dispatcher, MaxConcurrent: 4, HeartbeatInterval: time.Hour, MutationDeadline: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = host.Shutdown(ctx)
		_ = sessions.Shutdown(ctx)
	})
	wire := newExecCanaryWire()
	serveDone := make(chan error, 1)
	go func() { serveDone <- host.ServeAuthenticated(wire, authorizer) }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := helperHandshake(ctx, wire); err != nil {
		t.Fatal(err)
	}
	connection := &helperExecConn{message: wire, target: &resolver.TerminalTarget{}, request: ExecRequest{OperationID: operationID, Argv: []string{"/bin/sh", "-c", `printf x >> launches; cat > received; printf stdout-canary; printf stderr-canary >&2; exit 23`}, CWD: root}, events: make(chan ExecEvent, 1), done: make(chan struct{}), pending: make(map[string]chan helperFrame)}
	if err := connection.initialize(ctx); err != nil {
		t.Fatal(err)
	}
	input := append(bytes.Repeat([]byte("x"), 16384), bytes.Repeat([]byte("y"), 48)...)
	for _, part := range [][]byte{input[:16384], input[16384:]} {
		if n, err := connection.Write(part); err != nil || n != len(part) {
			t.Fatal("actual exec input failed", n, err)
		}
	}
	if err := connection.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	// Finish the input phase before deliberately detaching its carrier. The
	// event queue remains saturated, so the original reader cleanup/replay
	// assertions still exercise the same backpressure boundary.
	execution, err := executions.Get(operationID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot, err := execution.Wait(ctx); err != nil || snapshot.State != execprocess.StateExited || snapshot.Result.Code != 23 {
		t.Fatal("actual exec did not consume its input before detach", err)
	}
	deadline := time.Now().Add(time.Second)
	for len(connection.events) != cap(connection.events) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(connection.events) != cap(connection.events) {
		t.Fatal("actual exec queue did not saturate")
	}
	detached := make(chan error, 1)
	go func() { detached <- connection.Detach() }()
	select {
	case err := <-detached:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("detach blocked on saturated exec queue")
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for range connection.Events() {
		}
	}()
	select {
	case <-connection.readLoopDone:
	default:
		t.Fatal("detach returned before actual helper reader joined")
	}
	select {
	case <-drained:
	case <-time.After(time.Second):
		t.Fatal("helper event reader did not join")
	}
	select {
	case err := <-serveDone:
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatal("actual exec input attachment failed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("detached server attachment did not stop")
	}
	// The same operation remains replayable. Attachment must not launch again.
	wire = newExecCanaryWire()
	go func() { serveDone <- host.ServeAuthenticated(wire, authorizer) }()
	if _, err := helperHandshake(ctx, wire); err != nil {
		t.Fatal(err)
	}
	request := connection.request
	request.FromSequence = 1
	connection = &helperExecConn{message: wire, target: &resolver.TerminalTarget{}, request: request, events: make(chan ExecEvent, 16), done: make(chan struct{}), pending: make(map[string]chan helperFrame)}
	if err := connection.initialize(ctx); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	for events := connection.Events(); events != nil; {
		var event ExecEvent
		select {
		case value, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			event = value
		case <-ctx.Done():
			t.Fatal("actual exec did not complete after ordered input EOF", ctx.Err())
		}
		switch event.Stream {
		case "stdout":
			stdout.Write(event.Data)
		case "stderr":
			stderr.Write(event.Data)
		}
	}
	exitCode, err := connection.Wait()
	if err != nil || exitCode != 23 || stdout.String() != "stdout-canary" || stderr.String() != "stderr-canary" {
		t.Fatalf("exit=%d err=%v stdout=%q stderr=%q", exitCode, err, stdout.String(), stderr.String())
	}
	if err := connection.Cancel(); err != nil {
		t.Fatalf("already-completed exec cancel lost known result: %v", err)
	}
	if code, err := connection.Wait(); err != nil || code != 23 {
		t.Fatalf("cancel overwrote completed native result: %d/%v", code, err)
	}
	received, err := os.ReadFile(root + "/received")
	if err != nil || !bytes.Equal(received, input) {
		t.Fatal("actual exec EOF truncated stdin", len(received), err)
	}
	launches, readErr := os.ReadFile(root + "/launches")
	if readErr != nil || string(launches) != "x" {
		t.Fatalf("operation launch count changed: %q err=%v", launches, readErr)
	}
	_ = wire.Close()
	select {
	case <-serveDone:
	case <-time.After(time.Second):
		t.Fatal("host server did not stop after canary close")
	}
}
