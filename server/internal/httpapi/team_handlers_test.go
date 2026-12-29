package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/machinealias"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

type machineTeamHTTPStub struct {
	teamAPI
	calls       int
	actor, team string
	grant       teams.MachineGrantRequest
	machine     teams.MachineRequest
}

func (s *machineTeamHTTPStub) GrantMachine(_ context.Context, actor, team string, in teams.MachineGrantRequest) (teams.Team, error) {
	s.calls++
	s.actor = actor
	s.team = team
	s.grant = in
	return teams.Team{TeamID: team}, nil
}
func (s *machineTeamHTTPStub) Machine(_ context.Context, actor, team string, in teams.MachineRequest) (teams.Team, error) {
	s.calls++
	s.actor = actor
	s.team = team
	s.machine = in
	return teams.Team{TeamID: team}, nil
}
func TestTeamMachineHTTPExactResourceAndActor(t *testing.T) {
	s := &machineTeamHTTPStub{}
	mux := http.NewServeMux()
	pass := func(h http.Handler) http.Handler { return h }
	registerTeamRoutes(mux, s, pass, pass)
	for _, tc := range []struct {
		path, body    string
		authenticated bool
		status        int
	}{
		{"/machine-grants", `{"operation_id":"grant","expected_generation":3,"machine_id":"machine_a","audience":"selected_member","account_id":"recipient","capabilities":["exec"],"active":true}`, true, 200},
		{"/machines", `{"operation_id":"share","expected_generation":4,"machine_id":"machine_a","action":"share"}`, true, 200},
		{"/machines", `{"operation_id":"share","expected_generation":4,"machine_id":"machine_a","action":"share","account_id":"victim"}`, true, 400},
		{"/machine-grants", `{"operation_id":"grant"}`, false, 401},
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1/teams/team_a"+tc.path, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		if tc.authenticated {
			r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "actor"}}))
		}
		w := httptest.NewRecorder()
		before := s.calls
		mux.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s: status %d want %d", tc.path, w.Code, tc.status)
		}
		if tc.status != 200 && s.calls != before {
			t.Fatal("invalid request reached machine service")
		}
	}
	if s.calls != 2 || s.actor != "actor" || s.team != "team_a" || s.grant.AccountID != "recipient" || len(s.grant.Capabilities) != 1 || s.grant.Capabilities[0] != "exec" || s.machine.MachineID != "machine_a" {
		t.Fatal("machine request authority or exact capability lost")
	}
}

// A team change the policy's own tests refuse is a refusal that names the failing test, not a 500 that asks for a retry.
func TestTeamChangeRefusedByPolicyTests(t *testing.T) {
	failing := policy.Error{Path: "/tests/0/deny/0", Code: "test_failed", Message: "expected user:a@example.test to be denied exec on machine:db1, but the policy says allow"}
	for _, tc := range []struct {
		errors policy.Errors
		want   string
	}{
		{policy.Errors{failing}, "The access policy refuses this change, so nothing changed: " + failing.Message + " (/tests/0/deny/0 in the policy file)."},
		{policy.Errors{failing, failing, failing}, "The access policy refuses this change, so nothing changed: " + failing.Message + " (/tests/0/deny/0 in the policy file), and 2 more."},
		{policy.Errors{{Code: "policy_refuses", Message: "ask an owner or admin"}}, "The access policy refuses this change, so nothing changed: ask an owner or admin."},
	} {
		s := &suspendedTeamHTTPStub{err: fmt.Errorf("save: %w", &teams.PolicyInvalidError{Errors: tc.errors})}
		mux := http.NewServeMux()
		pass := func(h http.Handler) http.Handler { return h }
		registerTeamRoutes(mux, s, pass, pass)
		r := httptest.NewRequest(http.MethodPost, "/v1/teams/team_a/actions", strings.NewReader(`{"operation_id":"op_a","expected_generation":1,"action":"private_access","allow_private_access":true}`))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "actor"}}))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var body ErrorResponse
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		listed, _ := body.Error.Details["errors"].([]any)
		if w.Code != http.StatusUnprocessableEntity || body.Error.Code != "policy_refuses_change" || body.Error.Message != tc.want || len(listed) != len(tc.errors) {
			t.Errorf("%d %+v, want %q", w.Code, body.Error, tc.want)
		}
	}
}

type membersTeamHTTPStub struct {
	teamAPI
	calls               int
	actor, team, cursor string
	q                   string
	active              bool
	limit               int
	err                 error
}

func (s *membersTeamHTTPStub) Members(_ context.Context, actor, team, q string, active bool, cursor string, limit int) (paging.Page[teams.Member], error) {
	s.q, s.active = q, active
	s.calls++
	s.actor = actor
	s.team = team
	s.cursor = cursor
	s.limit = limit
	return paging.Page[teams.Member]{Items: []teams.Member{}}, s.err
}
func TestTeamMembersHTTP(t *testing.T) {
	s := &membersTeamHTTPStub{}
	mux := http.NewServeMux()
	pass := func(h http.Handler) http.Handler { return h }
	registerTeamRoutes(mux, s, pass, pass)
	for _, tc := range []struct {
		query         string
		authenticated bool
		err           error
		status        int
	}{
		{"", false, nil, 401}, {"?limit=201", true, nil, 400}, {"?limit=-1", true, nil, 400}, {"?limit=no", true, nil, 400},
		{"?limit=0", true, nil, 400}, {"?limit=2&cursor=bound&q=ana&active=true", true, nil, 200}, {"", true, teams.ErrInvalid, 400},
		{"", true, teams.ErrForbidden, 403}, {"", true, teams.ErrNotFound, 404}, {"", true, teams.ErrConflict, 409},
	} {
		r := httptest.NewRequest(http.MethodGet, "/v1/teams/team_a/members"+tc.query, nil)
		if tc.authenticated {
			r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "current_actor"}}))
		}
		s.err = tc.err
		before := s.calls
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("query=%s status=%d want=%d", tc.query, w.Code, tc.status)
		}
		if tc.status == 401 || tc.status == 400 && tc.err == nil {
			if before != s.calls {
				t.Fatal("invalid request reached service")
			}
		}
		if tc.status == 200 && (s.actor != "current_actor" || s.team != "team_a" || s.limit != 2 || s.cursor != "bound" || s.q != "ana" || !s.active) {
			t.Fatal("lost principal or pagination")
		}
	}
}

func TestTeamMembersHTTPDoesNotMapJoinedOperationalFailureToNotFound(t *testing.T) {
	s := &membersTeamHTTPStub{err: errors.Join(teams.ErrNotFound, syscall.EIO, errors.New("TEAM_DATABASE_SECRET"))}
	mux := http.NewServeMux()
	pass := func(h http.Handler) http.Handler { return h }
	registerTeamRoutes(mux, s, pass, pass)
	request, logs, reference := diagnosticRequest("/v1/teams/team_a/members")
	request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "current_actor"}}))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s, want operational failure", response.Code, response.Body.String())
	}
	var body ErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "internal_error" || body.Error.SupportReference != reference || body.Error.RequestID != "request_fault_01" || body.Error.CorrelationID != "correlation_fault_01" {
		t.Fatalf("response lost safe error identity: %+v", body.Error)
	}
	if strings.Contains(response.Body.String(), "TEAM_DATABASE_SECRET") || strings.Contains(logs.String(), "TEAM_DATABASE_SECRET") {
		t.Fatal("team operation failure exposed private error text")
	}
	decoder := json.NewDecoder(bytes.NewReader(logs.Bytes()))
	var event map[string]any
	if err := decoder.Decode(&event); err != nil {
		t.Fatalf("decode failure log: %v", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("expected one correlated failure log, extra=%v err=%v", extra, err)
	}
	if event["code"] != "internal_error" || event["cause"] != "system_error" || event["errno"] != float64(syscall.EIO) || event["support_reference"] != reference || event["correlation_id"] != "correlation_fault_01" || event["http_status"] != float64(http.StatusInternalServerError) {
		t.Fatalf("failure log lost original cause or correlation: %+v", event)
	}
}

type machineErrorTeamHTTPStub struct {
	teamAPI
	err error
}

func (s machineErrorTeamHTTPStub) Machine(context.Context, string, string, teams.MachineRequest) (teams.Team, error) {
	return teams.Team{}, s.err
}

// Returning a machine to a personal account names what stands in the way, as its own code each time.
func TestTeamMachineTransferToPersonalRefusalsHaveTheirOwnCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{teams.ErrMachineTeamResources, "machine_team_resources_active"},
		{teams.ErrMachineOtherTeam, "machine_team_resources_active"},
		{teams.ErrMachineOwnerLeft, "machine_owner_not_member"},
		{&machinealias.TakenError{Name: "nas", By: machinealias.Service, Conflict: teams.ErrMachineAliasConflict}, "machine_name_conflict"},
	} {
		mux := http.NewServeMux()
		pass := func(h http.Handler) http.Handler { return h }
		registerTeamRoutes(mux, machineErrorTeamHTTPStub{err: tc.err}, pass, pass)
		r := httptest.NewRequest(http.MethodPost, "/v1/teams/team_a/machines", strings.NewReader(`{"operation_id":"back","expected_generation":4,"machine_id":"machine_a","action":"transfer_to_personal","confirmation":"machine_a"}`))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "actor"}}))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"`+tc.code+`"`) {
			t.Fatalf("%v: status %d body %s", tc.err, w.Code, w.Body.String())
		}
	}
}

type inviteErrorTeamHTTPStub struct {
	teamAPI
	err error
}

func (s inviteErrorTeamHTTPStub) Invite(context.Context, string, string, teams.InviteRequest) (teams.Invitation, error) {
	return teams.Invitation{}, s.err
}

// Every invite refusal answers its own typed code; only a real generation conflict is team_changed.
func TestTeamInviteOfAMemberHasItsOwnCode(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
		says   string
	}{
		{teams.ErrAlreadyMember, http.StatusConflict, "already_member", "This person is already in the team"},
		{&teams.LimitError{Kind: "invitation", Used: 128, Limit: 128}, http.StatusConflict, "team_limit", "Team limit reached: 128 of 128"},
		{teams.ErrSeatRequired, http.StatusConflict, "seat_required", ""},
		{teams.ErrDomainNotVerified, http.StatusBadRequest, "invitation_domain_not_verified", ""},
		{teams.ErrForbidden, http.StatusForbidden, "forbidden", ""},
		{teams.ErrConflict, http.StatusConflict, "team_changed", ""},
	} {
		mux := http.NewServeMux()
		pass := func(h http.Handler) http.Handler { return h }
		registerTeamRoutes(mux, inviteErrorTeamHTTPStub{err: tc.err}, pass, pass)
		r := httptest.NewRequest(http.MethodPost, "/v1/teams/team_a/invitations", strings.NewReader(`{"operation_id":"inv","expected_generation":4,"email":"a@example.test"}`))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "actor"}}))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), `"`+tc.code+`"`) || !strings.Contains(w.Body.String(), tc.says) {
			t.Fatalf("%v: status %d body %s", tc.err, w.Code, w.Body.String())
		}
	}
}
