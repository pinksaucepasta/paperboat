package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	daemonpb "github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc/proto"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type accessMachineTestRuntime struct {
	mu      sync.Mutex
	dials   int
	closed  bool
	machine string
	port    int
	dial    func(context.Context) (net.Conn, error)
}

func (r *accessMachineTestRuntime) DialMachine(ctx context.Context, machine string, port int) (net.Conn, error) {
	r.mu.Lock()
	r.dials++
	r.machine, r.port = machine, port
	r.mu.Unlock()
	return r.dial(ctx)
}
func (r *accessMachineTestRuntime) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return nil
}

type accessMachineOutput struct{ line chan string }

func (w accessMachineOutput) Write(p []byte) (int, error) {
	select {
	case w.line <- string(p):
	default:
	}
	return len(p), nil
}

func withAccessMachineRuntime(ctx context.Context, runtime accessMachineRuntime, machineID string) context.Context {
	return withAccessDependencies(ctx, func(d *accessDependencies) {
		d.machineRuntime = func(*cobra.Command, string) (accessMachineRuntime, string, error) { return runtime, machineID, nil }
	})
}

func TestAccessMachineRejectsUnsafeListenerAndPortBeforeAuthentication(t *testing.T) {
	called := false
	ctx := withAccessDependencies(t.Context(), func(d *accessDependencies) {
		d.machineRuntime = func(*cobra.Command, string) (accessMachineRuntime, string, error) {
			called = true
			return nil, "", errors.New("unexpected")
		}
	})
	for _, args := range [][]string{{"machine", "--port", "0"}, {"machine", "--port", "70000"}, {"machine", "--port", "443", "--listen", "localhost:0"}} {
		command := accessMachineCobraCommandV1()
		command.SetContext(ctx)
		command.SetArgs(args)
		if err := command.Execute(); !errors.Is(err, errAccessMachineInvalid) || !strings.Contains(err.Error(), "--") {
			t.Fatalf("args=%v err=%v", args, err)
		}
	}
	if called {
		t.Fatal("invalid input reached authentication runtime")
	}
}

func TestAccessMachineForwardsFreshAuthorizedFlowsAndHalfClose(t *testing.T) {
	shorttemp.LocalRoot(t)
	origin, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var served sync.WaitGroup // the accept loop and every connection goroutine end before the test does
	t.Cleanup(func() { _ = origin.Close(); served.Wait() })
	served.Add(1)
	go func() {
		defer served.Done()
		for {
			connection, acceptErr := origin.Accept()
			if acceptErr != nil {
				return
			}
			served.Add(1)
			go func(c net.Conn) {
				defer served.Done()
				defer c.Close()
				request, _ := io.ReadAll(c)
				if len(request) > 0 {
					_, _ = c.Write([]byte("reply:" + string(request)))
				}
			}(connection)
		}
	}()
	runtime := &accessMachineTestRuntime{dial: func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp4", origin.Addr().String())
	}}
	ctx, cancel := context.WithCancel(withAccessMachineRuntime(t.Context(), runtime, "machine_01"))
	defer cancel()
	lines := make(chan string, 1)
	command := accessMachineCobraCommandV1()
	command.SetContext(ctx)
	command.SetOut(accessMachineOutput{line: lines})
	command.SetArgs([]string{"office", "--port", "5432", "--listen", "127.0.0.1:0"})
	result := make(chan error, 1)
	go func() { result <- command.Execute() }()
	var line string
	select {
	case line = <-lines:
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not become ready")
	}
	parts := strings.Split(strings.TrimSpace(line), " ")
	endpoint := parts[len(parts)-1]
	local, err := net.DialTimeout("tcp4", endpoint, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(local, "hello"); err != nil {
		t.Fatal(err)
	}
	if err = local.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(local)
	_ = local.Close()
	if err != nil || string(reply) != "reply:hello" {
		t.Fatalf("reply=%q err=%v", reply, err)
	}
	cancel()
	select {
	case err = <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("command exit: %v, want cancellation (exit 130) like pb access tunnel", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("command ignored cancellation")
	}
	runtime.mu.Lock()
	if runtime.dials < 2 || runtime.machine != "machine_01" || runtime.port != 5432 || !runtime.closed {
		t.Fatalf("runtime dials=%d machine=%q port=%d closed=%v", runtime.dials, runtime.machine, runtime.port, runtime.closed)
	}
	runtime.mu.Unlock()
}

func TestAccessMachineRuntimeErrorIsActionableAndDoesNotListen(t *testing.T) {
	ctx := withAccessDependencies(t.Context(), func(d *accessDependencies) {
		d.machineRuntime = func(*cobra.Command, string) (accessMachineRuntime, string, error) {
			return nil, "", fmt.Errorf("Paperboat sign-in credentials are unavailable; run the enrollment command from the Paperboat dashboard, then retry")
		}
	})
	command := accessMachineCobraCommandV1()
	command.SetContext(ctx)
	command.SetArgs([]string{"office", "--port", "443"})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "enrollment command from the Paperboat dashboard") {
		t.Fatalf("error=%v", err)
	}
}

func TestAccessMachineIsRegisteredExactlyOnce(t *testing.T) {
	root := newRootCommand()
	access, _, err := root.Find([]string{"access"})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, child := range access.Commands() {
		if child.Name() == "machine" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("access machine count=%d", count)
	}
}

func TestAccessMachineJSONOutputIsBoundedPublicState(t *testing.T) {
	runtime := &accessMachineTestRuntime{dial: func(context.Context) (net.Conn, error) {
		client, server := net.Pipe()
		go server.Close()
		return client, nil
	}}
	ctx, cancel := context.WithCancel(withAccessMachineRuntime(t.Context(), runtime, "machine_01"))
	lines := make(chan string, 1)
	command := accessMachineCobraCommandV1()
	command.SetContext(ctx)
	command.SetOut(accessMachineOutput{line: lines})
	command.SetArgs([]string{"office", "--port", "443", "--json"})
	done := make(chan error, 1)
	go func() { done <- command.Execute() }()
	var line string
	select {
	case line = <-lines:
	case <-time.After(5 * time.Second):
		t.Fatal("JSON output not written")
	}
	var result accessMachineResult
	if err := json.Unmarshal([]byte(line), &result); err != nil {
		t.Fatalf("output=%q: %v", line, err)
	}
	if result.Schema != "paperboat.machine-access/v1" || result.Kind != "machine_access" || result.MachineID != "machine_01" || result.RemotePort != 443 || !strings.HasPrefix(result.ListenAddress, "127.0.0.1:") {
		t.Fatalf("result=%#v", result)
	}
	for _, forbidden := range []string{"token", "credential", "grant", "private_key"} {
		if strings.Contains(strings.ToLower(line), forbidden) {
			t.Fatalf("unsafe output=%s", line)
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("JSON command ignored cancellation")
	}
}

type fakeMachineLocator struct {
	mu      sync.Mutex
	calls   int
	closed  bool
	answers []func() (*daemonpb.MachineAddress, error)
}

func (l *fakeMachineLocator) ResolveMachine(context.Context, string) (*daemonpb.MachineAddress, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	answer := l.answers[min(l.calls, len(l.answers)-1)]
	l.calls++
	return answer()
}

func (l *fakeMachineLocator) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	return nil
}

func machineAnswer(ports ...int32) func() (*daemonpb.MachineAddress, error) {
	return func() (*daemonpb.MachineAddress, error) {
		return &daemonpb.MachineAddress{MachineId: "machine_target", AssignedIp: "127.100.1.9", ForwardedPorts: ports}, nil
	}
}

func TestMachineServiceWaitReturnsOncetheDaemonPublishesTheExactPort(t *testing.T) {
	locator := &fakeMachineLocator{answers: []func() (*daemonpb.MachineAddress, error){machineAnswer(4322), machineAnswer(4322, 4321)}}
	if err := waitForMachineService(t.Context(), locator, "machine_target", 4321); err != nil || locator.calls != 2 {
		t.Fatalf("access returned before the exact port was published: calls=%d err=%v", locator.calls, err)
	}
}

// A team grant made a moment ago: the server lists the target but the daemon's inventory has not refreshed yet, so
// its first answer is NotFound. pb access waits for the daemon instead of failing (X-19 L>W).
func TestMachineServiceWaitWaitsForAMachineTheDaemonHasNotListedYet(t *testing.T) {
	locator := &fakeMachineLocator{answers: []func() (*daemonpb.MachineAddress, error){
		func() (*daemonpb.MachineAddress, error) {
			return nil, status.Error(codes.NotFound, "machine not found")
		},
		machineAnswer(4321)}}
	if err := waitForMachineService(t.Context(), locator, "machine_target", 4321); err != nil || locator.calls != 2 {
		t.Fatalf("calls=%d err=%v, want the second answer to open access", locator.calls, err)
	}
}

func TestMachineServiceWaitStopsOnUnknownMachineOrCancellation(t *testing.T) {
	unknown := &fakeMachineLocator{answers: []func() (*daemonpb.MachineAddress, error){
		func() (*daemonpb.MachineAddress, error) {
			return nil, status.Error(codes.NotFound, "machine not found")
		}}}
	short, stop := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer stop()
	if err := waitForMachineService(short, unknown, "machine_target", 4321); !errors.Is(err, resolver.ErrMachineNotFound) || unknown.calls < 2 {
		t.Fatalf("unknown machine: calls=%d err=%v, want polled until the deadline", unknown.calls, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	locator := &fakeMachineLocator{answers: []func() (*daemonpb.MachineAddress, error){func() (*daemonpb.MachineAddress, error) {
		cancel()
		return &daemonpb.MachineAddress{}, nil
	}}}
	if err := waitForMachineService(ctx, locator, "machine_target", 4321); !errors.Is(err, context.Canceled) || locator.calls != 1 {
		t.Fatalf("cancellation: calls=%d err=%v", locator.calls, err)
	}
}

func TestDaemonAccessRuntimeDialsTheAssignedAddressOfTheExactPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, portText, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	accepted := make(chan struct{})
	go func() {
		if connection, acceptErr := listener.Accept(); acceptErr == nil {
			connection.Close()
		}
		close(accepted)
	}()
	locator := &fakeMachineLocator{answers: []func() (*daemonpb.MachineAddress, error){func() (*daemonpb.MachineAddress, error) {
		return &daemonpb.MachineAddress{MachineId: "machine_target", AssignedIp: "127.0.0.1", ForwardedPorts: []int32{int32(port)}}, nil
	}}}
	runtime := &daemonAccessMachineRuntime{locator: locator}
	connection, err := runtime.DialMachine(t.Context(), "machine_target", port)
	if err != nil {
		t.Fatal(err)
	}
	connection.Close()
	<-accepted
	if err := runtime.Close(); err != nil || !locator.closed {
		t.Fatalf("daemon connection was not released: closed=%v err=%v", locator.closed, err)
	}
}

type fakeTeamAccess struct {
	workspace string
	team      api.Team
	err       error
}

func (f fakeTeamAccess) Workspace() string { return f.workspace }
func (f fakeTeamAccess) GetTeam(context.Context, string) (api.Team, error) {
	return f.team, f.err
}

func TestTeamMemberIsToldWhyASharedMachinePortIsNotOffered(t *testing.T) {
	cause := errors.New("wait for machine service on port 80")
	granted := api.UserMachine{Permissions: []string{"terminal", "private_access"}}
	for _, test := range []struct {
		name    string
		client  fakeTeamAccess
		machine api.UserMachine
		reason  commandRejectionReason
	}{
		{"no permission", fakeTeamAccess{workspace: "team-a", team: api.Team{AllowPrivateAccess: true}}, api.UserMachine{Permissions: []string{"terminal"}}, commandRejectPrivateAccessNoPermission},
		{"team setting off", fakeTeamAccess{workspace: "team-a"}, granted, commandRejectPrivateAccessTeamOff},
		// With the setting off the server drops private_access from the permissions: the setting is the reason.
		{"team setting off, permission dropped", fakeTeamAccess{workspace: "team-a"}, api.UserMachine{Permissions: []string{"terminal"}}, commandRejectPrivateAccessTeamOff},
	} {
		var rejection commandRejection
		err := explainTeamPrivateAccess(context.Background(), test.client, test.machine, cause)
		if !errors.As(err, &rejection) || rejection.reason != test.reason {
			t.Fatalf("%s: error = %v, want rejection %v", test.name, err, test.reason)
		}
	}
	// A personal machine, or an allowed team, keeps the original cause.
	for _, client := range []fakeTeamAccess{{workspace: "personal"}, {workspace: "team-a", team: api.Team{AllowPrivateAccess: true}}} {
		if err := explainTeamPrivateAccess(context.Background(), client, granted, cause); err != cause {
			t.Fatalf("error = %v, want the original cause for %+v", err, client)
		}
	}
}

// Round 29, test-r1: a port with no service ended "while reading the machine from the local Paperboat
// service: DeadlineExceeded" when the daemon call hit the same deadline; it is the wait for the port.
func TestMachineServiceWaitNamesTheWaitWhenTheDaemonCallTimesOut(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	locator := &fakeMachineLocator{answers: []func() (*daemonpb.MachineAddress, error){func() (*daemonpb.MachineAddress, error) {
		return nil, status.Error(codes.DeadlineExceeded, "context deadline exceeded")
	}}}
	err := waitForMachineService(ctx, locator, "machine_target", 4321)
	var step *accessMachineStepError
	if !errors.As(err, &step) || !strings.Contains(step.step, "waiting for the machine to offer port 4321") {
		t.Fatalf("err=%v, want the wait for the port named", err)
	}
}

type fakeGrants struct {
	code  string
	asked int
}

func (f *fakeGrants) IssueNativePrivateGrant(context.Context, api.NativePrivateGrantRequest) (api.NativePrivateGrant, error) {
	f.asked++
	return api.NativePrivateGrant{}, &api.APIError{Status: 403, Code: f.code}
}

// A port that an access rule closes ends the command at once with who can change it; every other refusal waits as before.
func TestAccessSaysAtOnceThatARuleBlocksThePort(t *testing.T) {
	for _, test := range []struct {
		code, want string
		offered    []int32
		asked      int
	}{
		{"port_blocked_by_owner", "An access rule blocks port 5432 on this machine; the machine's owner can change that.", nil, 1},
		{"port_blocked_by_team", "An access rule blocks port 5432 on this machine; a team admin can change that.", nil, 1},
		{"forbidden", "", nil, 1},
		{"port_blocked_by_team", "", []int32{5432}, 0}, // offered already: nothing to ask
	} {
		grants := &fakeGrants{code: test.code}
		locator := &fakeMachineLocator{answers: []func() (*daemonpb.MachineAddress, error){machineAnswer(test.offered...)}}
		got := ""
		if err := accessPortBlocked(t.Context(), locator, grants, "machine_target", 5432); err != nil {
			got = err.Error()
		}
		if got != test.want || grants.asked != test.asked || locator.calls != 1 {
			t.Errorf("%s: %q after %d questions and %d looks, want %q", test.code, got, grants.asked, locator.calls, test.want)
		}
	}
}
