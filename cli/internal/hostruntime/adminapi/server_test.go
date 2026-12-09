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
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

type fakeSupervisor struct {
	mu    sync.Mutex
	calls []Op
	err   error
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
func (f *fakeSupervisor) RestartHost(context.Context) error      { return f.record(OpRestartHost) }
func (f *fakeSupervisor) Reset(context.Context, ResetArgs) error { return f.record(OpReset) }
func (f *fakeSupervisor) Repair(context.Context) error           { return f.record(OpRepair) }
func (f *fakeSupervisor) UpdateNow(context.Context) (json.RawMessage, error) {
	return json.RawMessage(`{"started":true}`), f.record(OpUpdateNow)
}
func (f *fakeSupervisor) UpdateState(context.Context) (json.RawMessage, error) {
	return json.RawMessage(`{}`), f.record(OpUpdateState)
}
func (f *fakeSupervisor) Uninstall(context.Context) error            { return f.record(OpUninstall) }
func (f *fakeSupervisor) SetUser(context.Context, SetUserArgs) error { return f.record(OpSetUser) }
func (f *fakeSupervisor) RecipeBind(context.Context, RecipeBindArgs) error {
	return f.record(OpRecipeBind)
}
func (f *fakeSupervisor) RecipeRemove(context.Context) error { return f.record(OpRecipeRemove) }
func (f *fakeSupervisor) SetChannel(context.Context, SetChannelArgs) error {
	return f.record(OpSetChannel)
}
func (f *fakeSupervisor) KeepAwake(context.Context, KeepAwakeArgs) error {
	return f.record(OpKeepAwake)
}
func (f *fakeSupervisor) SSHAuthorizedKeys(context.Context, SSHAuthorizedKeysArgs) error {
	return f.record(OpSSHAuthorizedKeys)
}
func (f *fakeSupervisor) UpdateSettings(context.Context, UpdateSettingsArgs) error {
	return f.record(OpUpdateSettings)
}
func (f *fakeSupervisor) UpdateFrom(context.Context, UpdateFromArgs) (json.RawMessage, error) {
	return nil, f.record(OpUpdateFrom)
}
func (f *fakeSupervisor) Trust(context.Context) error { return f.record(OpTrust) }
func (f *fakeSupervisor) LoginUser() string           { return "alice" }

const testSSHKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHFE5lg/pEUmq1vtKZyeC0wZMfuxEabYY6HlEj0Df1A1 alice@example"

func validArgs(op Op) json.RawMessage {
	switch op {
	case OpSetUser:
		return json.RawMessage(`{"user":"bob"}`)
	case OpRecipeBind:
		return json.RawMessage(`{"token":"pbr_abc"}`)
	case OpSetChannel:
		return json.RawMessage(`{"channel":"beta"}`)
	case OpKeepAwake:
		return json.RawMessage(`{"on":true,"reason":"ssh session"}`)
	case OpSSHAuthorizedKeys:
		return json.RawMessage(`{"keys":["` + testSSHKey + `"],"principal":"alice"}`)
	case OpUpdateSettings:
		return json.RawMessage(`{"enabled":false,"local_time":"03:30"}`)
	case OpUpdateFrom:
		raw, _ := json.Marshal(UpdateFromArgs{Path: filepath.Join(os.TempDir(), "pb-release.tar.gz")})
		return raw
	}
	return nil
}

// Every op x every role: allowed ops reach the supervisor, refused ones never do and name the role and login user.
func TestRoleMatrixPerOperation(t *testing.T) {
	for op, need := range Required {
		for _, role := range []Role{RoleOther, RoleUser, RoleAdmin} {
			sup := &fakeSupervisor{}
			response := handle(context.Background(), role, Request{Op: op, Args: validArgs(op)}, sup, make(chan struct{}, 1))
			want := need == RoleOther || need == RoleUser && role != RoleOther || need == RoleAdmin && role == RoleAdmin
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

// A slow recipe enroll is not cut off: recipe-bind outlasts the host child's enroll limit, the client outlasts both.
func TestRecipeBindOutlastsTheHostChildEnroll(t *testing.T) {
	if opTimeout(OpRecipeBind) <= RecipeEnrollLimit || callTimeout(OpRecipeBind) <= opTimeout(OpRecipeBind) {
		t.Fatalf("recipe-bind %s, client %s, enroll limit %s", opTimeout(OpRecipeBind), callTimeout(OpRecipeBind), RecipeEnrollLimit)
	}
}

// update-from installs a file as the new pb: only an administrator (root, or an elevated Administrator) may ask.
func TestUpdateFromRefusesTheLoginUser(t *testing.T) {
	if Required[OpUpdateFrom] != RoleAdmin {
		t.Fatalf("update-from needs %s, want admin", Required[OpUpdateFrom])
	}
	sup := &fakeSupervisor{}
	response := handle(context.Background(), RoleUser, Request{Op: OpUpdateFrom, Args: validArgs(OpUpdateFrom)}, sup, make(chan struct{}, 1))
	if response.OK || response.Code != CodeRoleRequired || response.RoleRequired != RoleAdmin || len(sup.called()) != 0 {
		t.Fatalf("login user: %+v calls %v", response, sup.called())
	}
}

func TestUnknownOpIsRefusedWithoutCallingTheSupervisor(t *testing.T) {
	sup := &fakeSupervisor{}
	response := handle(context.Background(), RoleAdmin, Request{Op: "install"}, sup, make(chan struct{}, 1))
	if response.OK || response.Code != CodeUnknownOp || len(sup.called()) != 0 {
		t.Fatalf("unknown op: got %+v calls %v", response, sup.called())
	}
}

func TestArgumentsAreBoundedBeforeTheSupervisor(t *testing.T) {
	cases := map[string]Request{
		"unknown field":   {Op: OpSetUser, Args: json.RawMessage(`{"user":"bob","uid":0}`)},
		"bad user":        {Op: OpSetUser, Args: json.RawMessage(`{"user":"../root"}`)},
		"option user":     {Op: OpSetUser, Args: json.RawMessage(`{"user":"-x"}`)},
		"empty token":     {Op: OpRecipeBind, Args: json.RawMessage(`{"token":""}`)},
		"long token":      {Op: OpRecipeBind, Args: json.RawMessage(`{"token":"` + strings.Repeat("a", 4<<10+1) + `"}`)},
		"channel url":     {Op: OpSetChannel, Args: json.RawMessage(`{"channel":"https://evil"}`)},
		"args not object": {Op: OpReset, Args: json.RawMessage(`[1]`)},
		"long reason":     {Op: OpKeepAwake, Args: json.RawMessage(`{"on":true,"reason":"` + strings.Repeat("r", 201) + `"}`)},
		"update url":      {Op: OpUpdateFrom, Args: json.RawMessage(`{"path":"https://example.test/pb"}`)},
		"relative bundle": {Op: OpUpdateFrom, Args: json.RawMessage(`{"path":"pb.tar.gz"}`)},
		"dotted bundle":   {Op: OpUpdateFrom, Args: json.RawMessage(`{"path":"/tmp/../etc/pb"}`)},
		"no bundle":       {Op: OpUpdateFrom},
		"trust with args": {Op: OpTrust, Args: json.RawMessage(`{"domain":"evil.test"}`)},
		"not a key":       {Op: OpSSHAuthorizedKeys, Args: json.RawMessage(`{"keys":["ssh-ed25519 notbase64"],"principal":"alice"}`)},
		"two keys in one": {Op: OpSSHAuthorizedKeys, Args: json.RawMessage(`{"keys":["` + testSSHKey + `\n` + testSSHKey + `"],"principal":"alice"}`)},
		"too many keys":   {Op: OpSSHAuthorizedKeys, Args: json.RawMessage(`{"keys":[` + strings.TrimSuffix(strings.Repeat(`"`+testSSHKey+`",`, 65), ",") + `],"principal":"alice"}`)},
		"no principal":    {Op: OpSSHAuthorizedKeys, Args: json.RawMessage(`{"keys":["` + testSSHKey + `"]}`)},
		"bad time":        {Op: OpUpdateSettings, Args: json.RawMessage(`{"local_time":"3am"}`)},
		"empty settings":  {Op: OpUpdateSettings, Args: json.RawMessage(`{}`)},
	}
	for name, request := range cases {
		sup := &fakeSupervisor{}
		response := handle(context.Background(), RoleAdmin, request, sup, make(chan struct{}, 1))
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
		response := handle(context.Background(), RoleAdmin, Request{Op: OpRepair}, &fakeSupervisor{err: err}, make(chan struct{}, 1))
		if response.OK || response.Code != code {
			t.Errorf("%v: want %s, got %+v", err, code, response)
		}
	}
}

func TestReadMessageRefusesABodyOverTheLimit(t *testing.T) {
	big := `{"op":"status","args":{"pad":"` + strings.Repeat("a", MaxMessage) + `"}}`
	var request Request
	if err := readMessage(strings.NewReader(big), &request); !errors.Is(err, errTooLarge) {
		t.Fatalf("over-limit body: want errTooLarge, got %v", err)
	}
	if err := readMessage(strings.NewReader(`{"op":"status"}`), &request); err != nil || request.Op != OpStatus {
		t.Fatalf("small body: got %v %+v", err, request)
	}
	if err := readMessage(strings.NewReader(`not json`), &request); err == nil {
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
	if response := handle(ctx, RoleAdmin, Request{Op: OpReset}, sup, ops); response.OK || !strings.Contains(response.Error, "busy") {
		t.Fatalf("reset beside a running change: %+v", response)
	}
	if response := handle(context.Background(), RoleAdmin, Request{Op: OpStatus}, sup, ops); !response.OK {
		t.Fatalf("status waited for the change: %+v", response)
	}
	<-ops
	if response := handle(context.Background(), RoleAdmin, Request{Op: OpReset}, sup, ops); !response.OK || len(ops) != 0 {
		t.Fatalf("reset after the change: %+v (lock held: %d)", response, len(ops))
	}
	if calls := sup.called(); len(calls) != 2 || calls[0] != OpStatus || calls[1] != OpReset {
		t.Fatalf("calls %v", calls)
	}
}
