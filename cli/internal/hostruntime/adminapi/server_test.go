package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

type fakeSupervisor struct {
	mu    sync.Mutex
	calls []Op
	err   error
	hold  chan struct{}   // SSHAuthorizedKeys waits for it when set
	state json.RawMessage // UpdateState's result when set
	warm  bool            // LANScan's last argument
	file  *os.File        // LANOpen's socket
}

func (f *fakeSupervisor) record(op Op) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, op)
	return f.err
}
func (f *fakeSupervisor) called() []Op {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Op(nil), f.calls...)
}
func (f *fakeSupervisor) Status(context.Context) Status {
	f.record(OpStatus)
	return Status{LoginUser: "alice"}
}
func (f *fakeSupervisor) SetOnline(_ context.Context, online bool) error {
	if online {
		return f.record(OpOnline)
	}
	return f.record(OpOffline)
}
func (f *fakeSupervisor) RestartHost(context.Context) error { return f.record(OpRestartHost) }
func (f *fakeSupervisor) Reset(context.Context) error       { return f.record(OpReset) }
func (f *fakeSupervisor) Repair(context.Context) error      { return f.record(OpRepair) }
func (f *fakeSupervisor) ToServerVersion(context.Context, ToServerVersionArgs) (json.RawMessage, error) {
	return nil, f.record(OpToServerVersion)
}
func (f *fakeSupervisor) JoinVersion(context.Context, JoinVersionArgs) (json.RawMessage, error) {
	return nil, f.record(OpJoinVersion)
}
func (f *fakeSupervisor) UpdateNow(context.Context) (json.RawMessage, error) {
	return json.RawMessage(`{"started":true}`), f.record(OpUpdateNow)
}
func (f *fakeSupervisor) UpdateState(context.Context) (json.RawMessage, error) {
	if f.state != nil {
		return f.state, f.record(OpUpdateState)
	}
	return json.RawMessage(`{}`), f.record(OpUpdateState)
}
func (f *fakeSupervisor) Uninstall(context.Context) error            { return f.record(OpUninstall) }
func (f *fakeSupervisor) SetUser(context.Context, SetUserArgs) error { return f.record(OpSetUser) }
func (f *fakeSupervisor) RecipeBind(context.Context, RecipeBindArgs) (RecipeBound, error) {
	return RecipeBound{}, f.record(OpRecipeBind)
}
func (f *fakeSupervisor) KeepAwake(context.Context, KeepAwakeArgs) (Observation, error) {
	return Observation{Status: "applied"}, f.record(OpKeepAwake)
}
func (f *fakeSupervisor) SSHAuthorizedKeys(context.Context, SSHAuthorizedKeysArgs) error {
	err := f.record(OpSSHAuthorizedKeys)
	if f.hold != nil {
		<-f.hold
	}
	return err
}
func (f *fakeSupervisor) BindOwner(context.Context, BindOwnerArgs) error {
	return f.record(OpBindOwner)
}
func (f *fakeSupervisor) UpdateSettings(context.Context, UpdateSettingsArgs) error {
	return f.record(OpUpdateSettings)
}
func (f *fakeSupervisor) SetRoute(context.Context, SetRouteArgs) error { return f.record(OpSetRoute) }
func (f *fakeSupervisor) UpdateFrom(context.Context, UpdateFromArgs) (json.RawMessage, error) {
	return nil, f.record(OpUpdateFrom)
}
func (f *fakeSupervisor) Trust(context.Context) error { return f.record(OpTrust) }
func (f *fakeSupervisor) LANScan(_ context.Context, args LANScanArgs) (LANScan, error) {
	f.warm = args.Warm
	return LANScan{}, f.record(OpLANScan)
}
func (f *fakeSupervisor) LANOpen(LANOpenArgs) (*os.File, error) {
	return f.file, f.record(OpLANOpen)
}
func (f *fakeSupervisor) HostWorker(pid int) bool { return pid == hostWorkerPID }
func (f *fakeSupervisor) LoginUser() string       { return "alice" }

func validArgs(op Op) json.RawMessage {
	switch op {
	case OpSetUser:
		return json.RawMessage(`{"user":"bob"}`)
	case OpJoinVersion:
		return json.RawMessage(`{"version":"2026.12.10.1"}`)
	case OpToServerVersion:
		return json.RawMessage(`{"agreed":"2026.12.10.1"}`)
	case OpRecipeBind:
		return json.RawMessage(`{"token":"pbr_abc"}`)
	case OpKeepAwake:
		return json.RawMessage(`{"on":true,"reason":"ssh session"}`)
	case OpSSHAuthorizedKeys:
		return json.RawMessage(`{"signed":"header.claims.signature"}`)
	case OpLANOpen:
		return json.RawMessage(`{"tcp":"192.168.1.20:22"}`)
	case OpUpdateSettings:
		return json.RawMessage(`{"enabled":false,"local_time":"03:30"}`)
	case OpSetRoute:
		return json.RawMessage(`{"route":"next"}`)
	case OpUpdateFrom:
		raw, _ := json.Marshal(UpdateFromArgs{Path: filepath.Join(os.TempDir(), "pb-release.tar.gz")})
		return raw
	case OpBindOwner:
		return json.RawMessage(`{"account_id":"user_1","email":"ana@example.test","access_token":"at_1","issuer":"https://api.example.test"}`)
	}
	return nil
}

// Every op x every role: allowed ops reach the supervisor, refused ones never do and name the role and login user.
func TestRoleMatrixPerOperation(t *testing.T) {
	for op, need := range Required {
		for _, role := range []Role{RoleOther, RoleUser, RoleAdmin} {
			sup := &fakeSupervisor{}
			response := handle(context.Background(), as(role), Request{Op: op, Args: validArgs(op)}, sup, make(chan struct{}, 1))
			want := need == RoleOther || need == RoleUser && role != RoleOther || need == RoleAdmin && role == RoleAdmin
			if want && op == OpFailures { // the service answers it itself
				if !response.OK || len(sup.called()) != 0 {
					t.Errorf("%s as %s: want allowed, got %+v calls %v", op, role, response, sup.called())
				}
				continue
			}
			if want {
				if !response.OK || len(sup.called()) != 1 || sup.called()[0] != op {
					t.Errorf("%s as %s: want allowed and called, got %+v calls %v", op, role, response, sup.called())
				}
				continue
			}
			if response.OK || response.Code != CodeRoleRequired || response.RoleRequired != need || response.LoginUser != "alice" {
				t.Errorf("%s as %s: want role_required %s naming alice, got %+v", op, role, need, response)
			}
			if len(sup.called()) != 0 {
				t.Errorf("%s as %s: supervisor called despite refusal: %v", op, role, sup.called())
			}
		}
	}
}

// as is a fixed peer: the login user's own process, elevated for RoleAdmin; RoleOther is another OS user.
func as(role Role) peer {
	return func() caller { return caller{role: role, loginUser: role != RoleOther, pid: hostWorkerPID} }
}

// hostWorkerPID is the process fakeSupervisor takes for the host worker.
const hostWorkerPID = 4242

// Trust is per OS user: only the recorded login user's own processes (elevated or not) pin the owner.
// Another OS user or administrator is refused before the supervisor sees it.
func TestOnlyTheLoginUserCanBindTheOwner(t *testing.T) {
	bind := Request{Op: OpBindOwner, Args: validArgs(OpBindOwner)}
	anotherAdministrator := func() caller { return caller{role: RoleAdmin, pid: hostWorkerPID} }
	for name, who := range map[string]peer{"another OS user": as(RoleOther), "another administrator": anotherAdministrator} {
		sup := &fakeSupervisor{}
		response := handle(context.Background(), who, bind, sup, make(chan struct{}, 1))
		if response.OK || response.Code != CodeRoleRequired || response.RoleRequired != RoleUser || len(sup.called()) != 0 {
			t.Fatalf("bind-owner as %s: %+v calls %v", name, response, sup.called())
		}
	}
	for _, role := range []Role{RoleUser, RoleAdmin} {
		sup := &fakeSupervisor{}
		if response := handle(context.Background(), as(role), bind, sup, make(chan struct{}, 1)); !response.OK {
			t.Fatalf("bind-owner as the login user (%s): %+v", role, response)
		}
	}
}

// The scan runs as root and gets around macOS's own permission, so only the host worker may ask for it: another program of
// the login user, or an administrator, is refused, and nothing but warm can be chosen.
func TestOnlyTheHostWorkerMayScanAndOnlyChoosesWarm(t *testing.T) {
	stranger := caller{role: RoleUser, loginUser: true, pid: hostWorkerPID + 1}
	sup := &fakeSupervisor{}
	if response := handle(context.Background(), func() caller { return stranger }, Request{Op: OpLANOpen, Args: validArgs(OpLANOpen)}, sup, make(chan struct{}, 1)); response.Code != CodeRoleRequired || len(sup.called()) != 0 {
		t.Errorf("another program got a LAN socket: %+v calls %v", response, sup.called())
	}
	serve := func(who caller, args string) (Response, *fakeSupervisor) {
		sup := &fakeSupervisor{}
		return handle(context.Background(), func() caller { return who }, Request{Op: OpLANScan, Args: json.RawMessage(args)}, sup, make(chan struct{}, 1)), sup
	}
	for name, who := range map[string]caller{
		"another program of the login user": {role: RoleUser, loginUser: true, pid: hostWorkerPID + 1},
		"an unknown process":                {role: RoleUser, loginUser: true},
		"another administrator":             {role: RoleAdmin, pid: hostWorkerPID},
		"another OS user":                   {role: RoleOther, pid: hostWorkerPID},
	} {
		if response, sup := serve(who, `{"warm":true}`); response.OK || response.Code != CodeRoleRequired || len(sup.called()) != 0 {
			t.Errorf("%s: %+v calls %v", name, response, sup.called())
		}
	}
	worker := caller{role: RoleUser, loginUser: true, pid: hostWorkerPID}
	if response, sup := serve(worker, `{"warm":true}`); !response.OK || !sup.warm {
		t.Errorf("the host worker: %+v warm=%v", response, sup.warm)
	}
	for _, args := range []string{`{"warm":true,"target":"192.0.2.1"}`, `{"warm":"yes"}`} {
		if response, sup := serve(worker, args); response.Code != CodeBadRequest || len(sup.called()) != 0 {
			t.Errorf("%s: %+v calls %v", args, response, sup.called())
		}
	}
}

// A change that waited behind set-user is judged against the user set-user recorded, not the one at connect.
func TestAQueuedChangeIsCheckedAgainstTheNewLoginUser(t *testing.T) {
	for _, op := range []Op{OpBindOwner, OpReset} {
		ops := make(chan struct{}, 1)
		ops <- struct{}{} // set-user is running
		var setUserDone atomic.Bool
		who := func() caller {
			if setUserDone.Load() {
				return caller{role: RoleOther}
			}
			return caller{role: RoleUser, loginUser: true}
		}
		go func() {
			time.Sleep(20 * time.Millisecond)
			setUserDone.Store(true)
			<-ops
		}()
		sup := &fakeSupervisor{}
		response := handle(context.Background(), who, Request{Op: op, Args: validArgs(op)}, sup, ops)
		if response.OK || response.Code != CodeRoleRequired || len(sup.called()) != 0 || len(ops) != 0 {
			t.Fatalf("%s queued behind set-user: %+v calls %v (lock held: %d)", op, response, sup.called(), len(ops))
		}
	}
}

func TestUnknownOpIsRefusedWithoutCallingTheSupervisor(t *testing.T) {
	sup := &fakeSupervisor{}
	response := handle(context.Background(), as(RoleAdmin), Request{Op: "install"}, sup, make(chan struct{}, 1))
	if response.OK || response.Code != CodeUnknownOp || len(sup.called()) != 0 {
		t.Fatalf("unknown op: got %+v calls %v", response, sup.called())
	}
}

func TestArgumentsAreBoundedBeforeTheSupervisor(t *testing.T) {
	cases := map[string]Request{
		"unknown field":     {Op: OpSetUser, Args: json.RawMessage(`{"user":"bob","uid":0}`)},
		"bad user":          {Op: OpSetUser, Args: json.RawMessage(`{"user":"../root"}`)},
		"option user":       {Op: OpSetUser, Args: json.RawMessage(`{"user":"-x"}`)},
		"empty token":       {Op: OpRecipeBind, Args: json.RawMessage(`{"token":""}`)},
		"long token":        {Op: OpRecipeBind, Args: json.RawMessage(`{"token":"` + strings.Repeat("a", 4<<10+1) + `"}`)},
		"long name":         {Op: OpRecipeBind, Args: json.RawMessage(`{"token":"pbr_x","name":"` + strings.Repeat("n", 129) + `"}`)},
		"multi-line name":   {Op: OpRecipeBind, Args: json.RawMessage(`{"token":"pbr_x","name":"web\nx"}`)},
		"option name":       {Op: OpRecipeBind, Args: json.RawMessage(`{"token":"pbr_x","name":"--state-root=/x"}`)},
		"args not object":   {Op: OpSetUser, Args: json.RawMessage(`[1]`)},
		"long reason":       {Op: OpKeepAwake, Args: json.RawMessage(`{"on":true,"reason":"` + strings.Repeat("r", 201) + `"}`)},
		"oversized CA set":  {Op: OpSSHAuthorizedKeys, Args: json.RawMessage(`{"signed":"` + strings.Repeat("a", wire.MaxCASetTokenBytes+1) + `"}`)},
		"unsigned keys":     {Op: OpSSHAuthorizedKeys, Args: json.RawMessage(`{"keys":["ssh-ed25519 AAAA"],"principal":"pb:machine_1"}`)},
		"bind no account":   {Op: OpBindOwner, Args: json.RawMessage(`{"email":"ana@example.test","access_token":"at_1","issuer":"https://api.example.test"}`)},
		"bind no email":     {Op: OpBindOwner, Args: json.RawMessage(`{"account_id":"user_1","access_token":"at_1","issuer":"https://api.example.test"}`)},
		"bind no token":     {Op: OpBindOwner, Args: json.RawMessage(`{"account_id":"user_1","email":"ana@example.test","issuer":"https://api.example.test"}`)},
		"bind no issuer":    {Op: OpBindOwner, Args: json.RawMessage(`{"account_id":"user_1","email":"ana@example.test","access_token":"at_1"}`)},
		"bind long token":   {Op: OpBindOwner, Args: json.RawMessage(`{"account_id":"user_1","email":"ana@example.test","access_token":"` + strings.Repeat("a", 4<<10+1) + `"}`)},
		"bind bad account":  {Op: OpBindOwner, Args: json.RawMessage(`{"account_id":"user 1,*"}`)},
		"bind long account": {Op: OpBindOwner, Args: json.RawMessage(`{"account_id":"` + strings.Repeat("a", 129) + `"}`)},
		"bad time":          {Op: OpUpdateSettings, Args: json.RawMessage(`{"local_time":"3am"}`)},
		"empty settings":    {Op: OpUpdateSettings, Args: json.RawMessage(`{}`)},
		"LAN open nothing":  {Op: OpLANOpen, Args: json.RawMessage(`{}`)},
		"LAN open a name":   {Op: OpLANOpen, Args: json.RawMessage(`{"tcp":"nas.example.test:22"}`)},
		"LAN open both":     {Op: OpLANOpen, Args: json.RawMessage(`{"tcp":"192.168.1.20:22","wake":"192.168.1.20"}`)},
		"bad route":         {Op: OpSetRoute, Args: json.RawMessage(`{"route":"Next!"}`)},
		"update url":        {Op: OpUpdateFrom, Args: json.RawMessage(`{"path":"https://example.test/pb"}`)},
		"relative bundle":   {Op: OpUpdateFrom, Args: json.RawMessage(`{"path":"pb.tar.gz"}`)},
		"dotted bundle":     {Op: OpUpdateFrom, Args: json.RawMessage(`{"path":"/tmp/../etc/pb"}`)},
		"no bundle":         {Op: OpUpdateFrom},
		"trust with args":   {Op: OpTrust, Args: json.RawMessage(`{"domain":"evil.test"}`)},
	}
	for name, request := range cases {
		sup := &fakeSupervisor{}
		response := handle(context.Background(), as(RoleAdmin), request, sup, make(chan struct{}, 1))
		if response.OK || response.Code != CodeBadRequest || len(sup.called()) != 0 {
			t.Errorf("%s: want bad_request without a call, got %+v calls %v", name, response, sup.called())
		}
	}
}

func TestSupervisorErrorsMapToStableCodes(t *testing.T) {
	cases := map[error]string{
		statedir.ErrNotInstalled:                 CodeNotInstalled,
		ErrNotRoot:                               CodeUnavailable,
		errors.New("disk full"):                  CodeFailed,
		errors.Join(ErrNotRoot, errors.New("x")): CodeUnavailable,
		fmt.Errorf("guard: %w", ErrTrustPending): CodeTrustPending,
	}
	for err, code := range cases {
		response := handle(context.Background(), as(RoleAdmin), Request{Op: OpRepair}, &fakeSupervisor{err: err}, make(chan struct{}, 1))
		if response.OK || response.Code != code {
			t.Errorf("%v: want %s, got %+v", err, code, response)
		}
	}
}

func TestReadMessageRefusesABodyOverTheLimit(t *testing.T) {
	big := `{"op":"status","args":{"pad":"` + strings.Repeat("a", MaxMessage) + `"}}`
	var request Request
	if err := readMessage(strings.NewReader(big), &request, MaxMessage); !errors.Is(err, errTooLarge) {
		t.Fatalf("over-limit body: want errTooLarge, got %v", err)
	}
	if err := readMessage(strings.NewReader(`{"op":"status"}`), &request, MaxMessage); err != nil || request.Op != OpStatus {
		t.Fatalf("small body: got %v %+v", err, request)
	}
	if err := readMessage(strings.NewReader(`not json`), &request, MaxMessage); err == nil {
		t.Fatal("garbage body accepted")
	}
}

func TestResponseErrorMapping(t *testing.T) {
	err := responseError(Response{Code: CodeRoleRequired, RoleRequired: RoleAdmin, LoginUser: "alice", Error: "x"})
	var roleErr *RoleError
	if !errors.As(err, &roleErr) || roleErr.Need != RoleAdmin || roleErr.LoginUser != "alice" || !errors.Is(err, ErrRoleRequired) {
		t.Fatalf("role_required: got %#v", err)
	}
	// A role_required answer naming no valid role escalates to admin rather than doing nothing.
	if err := responseError(Response{Code: CodeRoleRequired}); !errors.As(err, &roleErr) || roleErr.Need != RoleAdmin {
		t.Fatalf("role_required without role: got %#v", err)
	}
	err = responseError(Response{Code: CodeUnavailable, Error: ErrNotRoot.Error()})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != CodeUnavailable || !errors.Is(err, ErrNotRoot) {
		t.Fatalf("unavailable: got %#v", err)
	}
	if err := responseError(Response{OK: true}); err != nil {
		t.Fatalf("ok: got %v", err)
	}
}

// A change waits for the one already running (and gives up as "busy" at its deadline); reads never wait.
func TestChangesRunOneAtATimeButReadsDoNotWait(t *testing.T) {
	ops := make(chan struct{}, 1)
	ops <- struct{}{} // another change is running
	sup := &fakeSupervisor{}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if response := handle(ctx, as(RoleAdmin), Request{Op: OpReset}, sup, ops); response.OK || !strings.Contains(response.Error, "busy") {
		t.Fatalf("reset beside a running change: %+v", response)
	}
	if response := handle(context.Background(), as(RoleAdmin), Request{Op: OpStatus}, sup, ops); !response.OK {
		t.Fatalf("status waited for the change: %+v", response)
	}
	<-ops
	if response := handle(context.Background(), as(RoleAdmin), Request{Op: OpReset}, sup, ops); !response.OK || len(ops) != 0 {
		t.Fatalf("reset after the change: %+v (lock held: %d)", response, len(ops))
	}
	if calls := sup.called(); len(calls) != 2 || calls[0] != OpStatus || calls[1] != OpReset {
		t.Fatalf("calls %v", calls)
	}
}

// A reset that failed before the wipe reaches pb reset as ErrStateKept with the failed step's own words, so the user is
// told their sign-in was kept only when it was.
func TestStateKeptCrossesTheConnectionWithItsStep(t *testing.T) {
	err := responseError(errorResponse(fmt.Errorf("stopping the host child failed: busy; %w", ErrStateKept)))
	if !errors.Is(err, ErrStateKept) || !strings.Contains(err.Error(), "stopping the host child failed") {
		t.Fatalf("got %v", err)
	}
	if err := responseError(errorResponse(errors.New("starting the sessions child failed"))); errors.Is(err, ErrStateKept) {
		t.Fatalf("a failure after the wipe crossed as state kept: %v", err)
	}
}

// paperboatd's "no owner bound" answer reaches the host child as ErrOwnerUntrusted, so it can tell the user what to run.
func TestOwnerUntrustedCrossesTheConnection(t *testing.T) {
	if err := responseError(errorResponse(fmt.Errorf("managed SSH: %w", ErrOwnerUntrusted))); !errors.Is(err, ErrOwnerUntrusted) {
		t.Fatalf("got %v", err)
	}
}

// AB4: an op that fails but could read part of its answer (update state beside a corrupt record) sends both.
func TestFailedOpKeepsItsPartialResult(t *testing.T) {
	sup := &fakeSupervisor{err: errors.New("pending.json is corrupt"), state: json.RawMessage(`{"version":"1.2.3"}`)}
	response := handle(context.Background(), as(RoleOther), Request{Op: OpUpdateState}, sup, make(chan struct{}, 1))
	if response.OK || response.Code != CodeFailed || string(response.Result) != `{"version":"1.2.3"}` {
		t.Fatalf("response %+v", response)
	}
}
