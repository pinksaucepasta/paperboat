package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTeamInviteUsesEmailBeforeSignup(t *testing.T) {
	for _, jsonOutput := range []bool{false, true} {
		t.Run(map[bool]string{false: "text", true: "json"}[jsonOutput], func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if teamFixtureUpdatePolicy(w, r) {
					return
				}
				if r.URL.Path == "/v1/client-configuration" {
					http.NotFound(w, r) // the look-up only adds a hint: the invitation still counts
					return
				}
				calls++
				var input map[string]any
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				operation, ok := input["operation_id"].(string)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/teams/team_1/invitations" || input["email"] != "new.member@example.test" || input["account_id"] != nil || input["expected_generation"] != float64(3) || !ok || operation == "" || r.Header.Get("Idempotency-Key") != operation {
					t.Error("invitation did not use one email selector with its operation and team generation")
					w.WriteHeader(400)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"invitation_id":"inv_1","team_id":"team_1","email":"new.member@example.test","account_id":"","role":"member","state":"pending","expires_at":"2026-10-20T00:00:00Z"}}`))
			}))
			defer server.Close()
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.json")
			writeTestProfile(t, dir, configPath, server.URL)
			args := []string{"team", "invite", "team_1", "new.member@example.test", "--generation", "3", "--server", server.URL, "--config", configPath}
			if jsonOutput {
				args = append(args, "--json")
			}
			var output bytes.Buffer
			if code := run(t.Context(), args, &output, &output); code != 0 || calls != 1 {
				t.Fatalf("invite exit=%d requests=%d", code, calls)
			}
			if jsonOutput {
				var result map[string]any
				if err := json.Unmarshal(output.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				if result["email"] != "new.member@example.test" || result["account_id"] != "" || result["state"] != "pending" {
					t.Fatal("pre-signup recipient or pending state was lost")
				}
			} else if !strings.Contains(output.String(), "new.member@example.test") || !strings.Contains(strings.ToLower(output.String()), "verify") {
				t.Fatal("invite omitted the recipient or verified-sign-in next step")
			}
		})
	}
}

func TestTeamInvitationInventoryShowsPendingEmailVerification(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/v1/team-invitations" || r.URL.Query().Get("state") != "pending" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"items":      []map[string]any{{"invitation_id": "inv_1", "team_id": "team_1", "email": "new.member@example.test", "account_id": "", "state": "pending", "expires_at": "2026-10-20T00:00:00Z"}},
			"pagination": map[string]any{"limit": echoedLimit(r), "offset": 0, "total": 1, "next_offset": nil},
		}})
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	var output bytes.Buffer
	code := run(t.Context(), []string{"team", "invitations", "--server", server.URL, "--config", configPath}, &output, &output)
	for _, wanted := range []string{"new.member@example.test", "pending", "verify"} {
		if code != 0 || !strings.Contains(output.String(), wanted) {
			t.Fatalf("inventory omitted %q; exit=%d", wanted, code)
		}
	}
}

func TestTeamDeleteRequiresExactConfirmationBeforeRequest(t *testing.T) {
	mutated := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		mutated = true
		http.Error(w, "unexpected", 500)
	}))
	defer server.Close()
	var out bytes.Buffer
	code := run(context.Background(), []string{"team", "delete", "team_1", "--generation", "3", "--server", server.URL}, &out, &out)
	if code != 2 || mutated || !strings.Contains(out.String(), "--yes") {
		t.Fatalf("code=%d mutated=%t output=%q", code, mutated, out.String())
	}
}

func TestTeamUnknownSubcommandReturnsInvocationError(t *testing.T) {
	for _, tc := range []struct {
		name        string
		helpArgs    []string
		helpText    string
		unknownArgs []string
		message     string
		helpCommand string
	}{
		{
			name:     "team",
			helpArgs: []string{"team"}, helpText: "Manage teams",
			unknownArgs: []string{"team", "not-a-team-action"},
			message:     "unknown team action", helpCommand: "pb team --help",
		},
		{
			name:     "team machine",
			helpArgs: []string{"team", "machine"}, helpText: "Share a personal enrollment",
			unknownArgs: []string{"team", "machine", "not-a-machine-action"},
			message:     "unknown team machine action", helpCommand: "pb team machine --help",
		},
		{
			name:     "env team",
			helpArgs: []string{"env", "team"}, helpText: "The owner turns team variables on once with create",
			unknownArgs: []string{"env", "team", "not-a-team-env-action"},
			message:     "unknown ENV team action", helpCommand: "pb env team --help",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			if code := run(context.Background(), tc.helpArgs, &output, &output); code != 0 || !strings.Contains(output.String(), tc.helpText) {
				t.Fatalf("bare group help: code=%d output=%q", code, output.String())
			}

			output.Reset()
			code := run(context.Background(), tc.unknownArgs, &output, &output)
			if code != 2 || !strings.Contains(output.String(), tc.message) || !strings.Contains(output.String(), tc.helpCommand) {
				t.Fatalf("unknown group action: code=%d output=%q", code, output.String())
			}
		})
	}
}

func TestTeamGrantRequiresValidPermissionAndMember(t *testing.T) {
	for _, args := range [][]string{{"acct_2", "env", "env_1", "manage"}, {"not an account", "env", "env_1", "read"}} {
		var out bytes.Buffer
		code := run(context.Background(), append([]string{"team", "grant", "team_1"}, args...), &out, &out)
		if code != 2 || !strings.Contains(out.String(), "read/write") && !strings.Contains(out.String(), "email address or account ID") {
			t.Fatalf("%v: code=%d output=%q", args, code, out.String())
		}
	}
}

// A change names the member by email address and needs no --generation: both are looked up. A given --generation is
// sent as it is, so a script still cannot overwrite a change it has not seen.
func TestTeamRoleLooksUpMemberAndGeneration(t *testing.T) {
	for _, test := range []struct {
		flags      []string
		generation float64
	}{{nil, 7}, {[]string{"--generation", "3"}, 3}} {
		var got map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if teamFixtureUpdatePolicy(w, r) {
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/client-configuration":
				_, _ = w.Write([]byte(`{"data":{"version":"1","machines_url":"https://console.example.test/machines","features":["own_accounts"]}}`))
			case "/v1/teams/acme":
				_, _ = w.Write([]byte(`{"data":{"team_id":"acme","generation":7}}`))
			case "/v1/teams/acme/members":
				_, _ = w.Write([]byte(`{"data":{"items":[{"account_id":"acct_2","email":"Ana@example.test","role":"member","active":true}],"total":1}}`))
			case "/v1/teams/acme/actions":
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				_, _ = w.Write([]byte(`{"data":{"team_id":"acme","generation":8}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		dir := t.TempDir()
		configPath := filepath.Join(dir, "config.json")
		writeTestProfile(t, dir, configPath, server.URL)
		role := func(member string) (int, string) {
			var out bytes.Buffer
			args := append([]string{"team", "role", "acme", member, "auditor", "--config", configPath, "--server", server.URL}, test.flags...)
			return run(t.Context(), args, &out, &out), out.String()
		}
		if code, out := role("ana@example.test"); code != 0 || out != "ana@example.test is now auditor in acme.\n" {
			t.Fatalf("code=%d output=%q", code, out)
		}
		if got["account_id"] != "acct_2" || got["expected_generation"] != test.generation || got["role"] != "auditor" {
			t.Errorf("sent %v", got)
		}
		got = nil
		var out bytes.Buffer
		billing := []string{"team", "role", "acme", "ana@example.test", "billing", "--config", configPath, "--server", server.URL}
		if code := run(t.Context(), billing, &out, &out); code == 0 || got != nil || !strings.Contains(out.String(), "no billing role") {
			t.Errorf("a billing role on a server without billing: code=%d sent=%v output=%q", code, got, out.String())
		}
		if code, out := role("bob@example.test"); code == 0 || got != nil || !strings.Contains(out, "not a member of acme") {
			t.Errorf("unknown member: code=%d sent=%v output=%q", code, got, out)
		}
	}
}

func TestTeamDeclineInvitation(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusConflict} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if teamFixtureUpdatePolicy(w, r) {
					return
				}
				calls++
				var body struct {
					OperationID string `json:"operation_id"`
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/team-invitations/inv_1/decline" || r.Header.Get("Authorization") == "" {
					t.Errorf("wrong invitation request: %s %s", r.Method, r.URL.Path)
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.OperationID == "" || r.Header.Get("Idempotency-Key") != body.OperationID {
					t.Error("missing consistent operation identity")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if status == http.StatusOK {
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"invitation_id": "inv_1", "team_id": "team_1", "state": "cancelled"}})
				} else {
					json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "invitation_conflict", "message": "Reload invitation."}})
				}
			}))
			defer server.Close()
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.json")
			writeTestProfile(t, dir, configPath, server.URL)
			var out bytes.Buffer
			code := run(context.Background(), []string{"team", "decline", "inv_1", "--json", "--config", configPath, "--server", server.URL}, &out, &out)
			if calls != 1 {
				t.Fatalf("decline calls=%d code=%d output=%s", calls, code, out.String())
			}
			if status != http.StatusOK {
				if code == 0 {
					t.Fatal("decline rejection reported success")
				}
				return
			}
			var result struct{ InvitationID, State string }
			var raw map[string]any
			if code != 0 || json.Unmarshal(out.Bytes(), &raw) != nil {
				t.Fatalf("code=%d output=%s", code, out.String())
			}
			result.InvitationID, _ = raw["invitation_id"].(string)
			result.State, _ = raw["state"].(string)
			if result.InvitationID != "inv_1" || result.State != "cancelled" {
				t.Fatalf("result=%+v", result)
			}
		})
	}
}

func TestTeamMachineGrantRejectsAmbiguousAudienceAndImplicitCapabilities(t *testing.T) {
	for _, flags := range [][]string{
		{"--capability", "terminal"},
		{"--all-members", "--member", "acct_2", "--capability", "terminal"},
		{"--all-members", "--capability", "publish"},
		{"--all-members", "--capability", "terminal,terminal"},
	} {
		var out bytes.Buffer
		args := append([]string{"team", "machine", "grant", "team_1", "machine_1", "--generation", "3"}, flags...)
		if code := run(context.Background(), args, &out, &out); code != 2 {
			t.Fatalf("%v: code=%d output=%s", flags, code, out.String())
		}
	}
}
func TestTeamMachineTransferRequiresExactConfirmationBeforeRequest(t *testing.T) {
	for _, action := range []string{"transfer-to-team", "transfer-to-personal", "remove"} {
		requested := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if teamFixtureUpdatePolicy(w, r) {
				return
			}
			requested = true
			http.Error(w, "unexpected", 500)
		}))
		var out bytes.Buffer
		code := run(context.Background(), []string{"team", "machine", action, "team_1", "machine_1", "--generation", "3", "--server", server.URL}, &out, &out)
		server.Close()
		if code != 2 || requested || !strings.Contains(out.String(), "--yes") {
			t.Fatalf("%s code=%d requested=%v output=%s", action, code, requested, out.String())
		}
	}
}

func TestTeamMachineTransferToPersonalSendsTheExactAction(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/teams/team_1/machines" || json.NewDecoder(r.Body).Decode(&got) != nil {
			http.Error(w, "unexpected", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"team_id":"team_1","generation":4}}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	var out bytes.Buffer
	code := run(t.Context(), []string{"team", "machine", "transfer-to-personal", "team_1", "machine_1", "--generation", "3", "--yes", "--server", server.URL, "--config", configPath}, &out, &out)
	if code != 0 || got["action"] != "transfer_to_personal" || got["machine_id"] != "machine_1" || got["confirmation"] != "machine_1" || got["expected_generation"] != float64(3) {
		t.Fatalf("code=%d request=%v output=%s", code, got, out.String())
	}
}

func teamFixtureUpdatePolicy(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.Path != "/v1/client/update-policy" {
		return false
	}
	json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"schema": "paperboat.client-update-policy/v1", "revision": 1, "minimum_version": "2026.09.05.0", "reason": "Supported fixture protocol"}})
	return true
}

type teamFailAtWriter struct {
	writes int
	failAt int
	err    error
	output bytes.Buffer
}

func (w *teamFailAtWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes == w.failAt {
		return 0, w.err
	}
	return w.output.Write(p)
}

func TestTeamHumanOutputReturnsWriterFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		failAt int
	}{
		{name: "list row", args: []string{"team", "list"}, failAt: 1},
		{name: "ENV status", args: []string{"team", "get", "team_1"}, failAt: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/client/update-policy":
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"schema": "paperboat.client-update-policy/v1", "revision": 1, "minimum_version": "2026.09.05.0", "reason": "Supported fixture protocol"}})
				case "/v1/teams":
					json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"team_id": "team_1", "owner_account": "acct_1", "generation": 4}}})
				case "/v1/teams/team_1":
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
						"env_status": "ready", "team_id": "team_1", "owner_account": "acct_1", "generation": 4,
						"deleted": false, "member_count": 0, "grant_count": 0, "machine_count": 0, "machine_grants": []any{},
					}})
				case "/v1/teams/team_1/members", "/v1/teams/team_1/grants", "/v1/teams/team_1/machines":
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": []any{}, "total": 0}})
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.json")
			writeTestProfile(t, dir, configPath, server.URL)
			args := append([]string{}, tc.args...)
			args = append(args, "--config", configPath, "--server", server.URL)
			writer := &teamFailAtWriter{failAt: tc.failAt, err: errors.New("private team output canary")}
			if code := run(context.Background(), args, writer, writer); code == 0 {
				t.Fatalf("team command succeeded after output write %d failed", tc.failAt)
			}
			if strings.Contains(writer.output.String(), "private team output canary") {
				t.Fatal("writer error text escaped to user output")
			}
		})
	}
}

func TestTeamGetPreservesIdentitySuspensionAndResourcePermissions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/teams/team_1/members":
			// Two pages: the client follows next_cursor.
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"data":{"items":[{"account_id":"acct_member","role":"admin","active":true}],"next_cursor":"c2","total":2}}`))
			} else if r.URL.Query().Get("cursor") == "c2" {
				_, _ = w.Write([]byte(`{"data":{"items":[{"account_id":"acct_removed","role":"member","active":false}],"total":2}}`))
			} else {
				http.NotFound(w, r)
			}
		case "/v1/teams/team_1/grants":
			_, _ = w.Write([]byte(`{"data":{"items":[
    {"account_id":"acct_member","resource_kind":"tunnel","resource_id":"tunnel_1","permission":"use","active":true},
    {"account_id":"acct_member","resource_kind":"tunnel","resource_id":"tunnel_revoked","permission":"manage","active":false}
   ],"total":2}}`))
		case "/v1/teams/team_1/machines":
			_, _ = w.Write([]byte(`{"data":{"items":[],"total":0}}`))
		case "/v1/teams/team_1":
			_, _ = w.Write([]byte(`{"data":{
   "team_id":"team_1", "name":"Research crew", "owner_account":"acct_owner",
   "generation":7, "suspended":true, "member_count":2, "grant_count":2, "machine_count":0,
   "terminal_session_grants":[
    {"terminal_session_id":"terminal_1","audience":"all_members","role":"viewer","generation":2,"active":true}
   ]
  }}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	for _, asJSON := range []bool{false, true} {
		args := []string{"team", "get", "team_1", "--config", configPath, "--server", server.URL}
		if asJSON {
			args = append(args, "--json")
		}
		var output bytes.Buffer
		if code := run(t.Context(), args, &output, &output); code != 0 {
			t.Fatalf("exit=%d output=%s", code, &output)
		}
		if asJSON {
			var result map[string]any
			if err := json.Unmarshal(output.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result["name"] != "Research crew" || result["suspended"] != true || result["terminal_session_grants"] == nil {
				t.Errorf("JSON lost team identity or suspension: %s", &output)
			}
			continue
		}
		for _, want := range []string{"Name: Research crew", "State: suspended", "acct_member admin", "tunnel tunnel_1 acct_member use"} {
			if !strings.Contains(strings.Join(strings.Fields(output.String()), " "), want) {
				t.Errorf("missing %q in %s", want, &output)
			}
		}
		for _, revoked := range []string{"acct_removed", "tunnel_revoked"} {
			if strings.Contains(output.String(), revoked) {
				t.Errorf("inactive access shown as current: %s", &output)
			}
		}
	}
}

// Contract of eae0e0a: POST /v1/teams {operation_id, team_id, seats, interval,
// success_url, cancel_url} with Idempotency-Key == operation_id returns the
// Checkout URL; the team exists only after payment.
func TestTeamCreateIsPaidFirstAndWaitsUntilTheTeamExists(t *testing.T) {
	ctx := withTimings(t.Context(), func(timings *commandTimings) { timings.teamCreatePoll = time.Millisecond })
	var opened string
	ctx = withHostDependencies(ctx, func(d *hostDependencies) {
		d.isTerminal = func() bool { return true }
		d.openBrowser = func(target string) error { opened = target; return nil }
	})
	var operations []string
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/billing/workspaces/personal":
			_, _ = w.Write([]byte(`{"data":{"limits":{}}}`))
		case "GET /v1/client-configuration":
			_, _ = w.Write([]byte(`{"data":{"version":"1","machines_url":"https://console.example.test/machines","cli_verification_url":"https://console.example.test/cli","console_url":"https://console.example.test/","purchase_consent":{"version":"2026-11-19","text":"No refunds."}}}`))
		case "POST /v1/teams":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			operation, _ := input["operation_id"].(string)
			operations = append(operations, operation)
			if operation == "" || r.Header.Get("Idempotency-Key") != operation || input["team_id"] != "acme" || input["seats"] != float64(3) || input["interval"] != "year" ||
				input["success_url"] != "https://console.example.test/team?created=acme" || input["cancel_url"] != "https://console.example.test/team" {
				t.Errorf("create request violates the paid-first contract: %v key=%q", input, r.Header.Get("Idempotency-Key"))
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"error":{"code":"validation_failed","message":"bad","request_id":"r","details":{}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"url":"https://checkout.example.test/c/pay_1"}}`))
		case "GET /v1/teams/acme":
			polls++
			if polls < 3 {
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"missing","request_id":"r","details":{}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"team_id":"acme","owner_account":"acc_1","generation":1}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	args := []string{"team", "create", "acme", "--seats", "3", "--interval", "year", "--accept-terms", "--server", server.URL, "--config", configPath}
	var output bytes.Buffer
	if code := run(ctx, args, &output, &output); code != 0 {
		t.Fatalf("exit=%d output=%s", code, output.String())
	}
	if opened != "https://checkout.example.test/c/pay_1" || !strings.Contains(output.String(), "https://checkout.example.test/c/pay_1") || !strings.Contains(strings.Join(strings.Fields(output.String()), " "), "Team: acme") || polls != 3 {
		t.Fatalf("opened=%q polls=%d output=%s", opened, polls, output.String())
	}
	// The same command again reuses the same order.
	output.Reset()
	polls = 2
	if code := run(ctx, args, &output, &output); code != 0 || len(operations) != 2 || operations[0] != operations[1] {
		t.Fatalf("repeat exit=%d operations=%v", code, operations)
	}
}

func TestTeamCreateNamesAReservedTeamAndNoWaitStopsAtCheckout(t *testing.T) {
	reserved := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/billing/workspaces/personal":
			_, _ = w.Write([]byte(`{"data":{"limits":{}}}`))
		case "/v1/client-configuration":
			_, _ = w.Write([]byte(`{"data":{"version":"1","machines_url":"https://console.example.test/machines","cli_verification_url":"https://console.example.test/cli","console_url":"https://console.example.test","purchase_consent":{"version":"2026-11-19","text":"No refunds."}}}`))
		case "/v1/teams":
			if reserved {
				w.WriteHeader(409)
				_, _ = w.Write([]byte(`{"error":{"code":"team_reserved","message":"reserved","request_id":"r","details":{}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":{"url":"https://checkout.example.test/c/pay_2"}}`))
		default:
			t.Errorf("--no-wait polled %s", r.URL.Path)
		}
	}))
	defer server.Close()
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) { d.openBrowser = func(string) error { return errors.New("no browser") } })
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	base := []string{"team", "create", "acme", "--no-wait", "--accept-terms", "--server", server.URL, "--config", configPath}
	var output bytes.Buffer
	if code := run(ctx, append(base, "--json"), &output, &output); code != 0 || !strings.Contains(output.String(), `"state":"awaiting_payment"`) || !strings.Contains(output.String(), "pay_2") {
		t.Fatalf("no-wait exit=%d output=%s", code, output.String())
	}
	reserved = true
	output.Reset()
	if code := run(ctx, base, &output, &output); code == 0 || !strings.Contains(output.String(), "already reserved") {
		t.Fatalf("reserved exit=%d output=%s", code, output.String())
	}
}

// The seat range is the server's: its seats limit refuses locally, and without it only a count below one does.
func TestTeamCreateSeatRangeFollowsTheServerLimit(t *testing.T) {
	for _, c := range []struct {
		name, overview, seats, refusal string
		status                         int
	}{
		{"above the server maximum", `{"data":{"limits":{"seats":{"used":0,"min":1,"limit":2}}}}`, "3", "at most 2", 200},
		{"at the server maximum", `{"data":{"limits":{"seats":{"used":0,"min":1,"limit":2}}}}`, "2", "", 200},
		{"below the server minimum", `{"data":{"limits":{"seats":{"used":0,"min":3,"limit":5}}}}`, "2", "at least 3", 200},
		{"no seat range published", `{"data":{"limits":{}}}`, "20000", "", 200},
		{"overview unavailable", `{"error":{"code":"not_found","message":"missing","request_id":"r","details":{}}}`, "20000", "", 404},
		{"below one", `{"data":{"limits":{}}}`, "0", "at least 1", 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			created := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if teamFixtureUpdatePolicy(w, r) {
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/billing/workspaces/personal":
					w.WriteHeader(c.status)
					_, _ = w.Write([]byte(c.overview))
				case "GET /v1/client-configuration":
					_, _ = w.Write([]byte(`{"data":{"version":"1","machines_url":"https://console.example.test/machines","console_url":"https://console.example.test","purchase_consent":{"version":"2026-11-19","text":"No refunds."}}}`))
				case "POST /v1/teams":
					created++
					_, _ = w.Write([]byte(`{"data":{"url":"https://checkout.example.test/c/pay_3"}}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			ctx := withHostDependencies(t.Context(), func(d *hostDependencies) { d.openBrowser = func(string) error { return nil } })
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.json")
			writeTestProfile(t, dir, configPath, server.URL)
			var output bytes.Buffer
			code := run(ctx, []string{"team", "create", "acme", "--seats", c.seats, "--no-wait", "--accept-terms", "--server", server.URL, "--config", configPath}, &output, &output)
			if c.refusal == "" {
				if code != 0 || created != 1 {
					t.Fatalf("exit=%d created=%d output=%s", code, created, output.String())
				}
			} else if code == 0 || created != 0 || !strings.Contains(output.String(), c.refusal) {
				t.Fatalf("exit=%d created=%d output=%s", code, created, output.String())
			}
		})
	}
}

func TestTeamInviteExplainsSeatRequiredFromTheErrorCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"seat_required","message":"wording may change","request_id":"r","details":{}}}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	var output bytes.Buffer
	args := []string{"team", "invite", "team_1", "new.member@example.test", "--generation", "3", "--server", server.URL, "--config", configPath}
	if code := run(t.Context(), args, &output, &output); code == 0 || !strings.Contains(output.String(), "No free seat") || !strings.Contains(output.String(), "cancel-invite") {
		t.Fatalf("exit=%d output=%s", code, output.String())
	}
}

// Inviting a current member names that step and what to do, not "state changed".
func TestTeamInviteOfACurrentMemberSaysSo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"already_member","message":"wording may change","request_id":"r","details":{}}}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	var output bytes.Buffer
	args := []string{"team", "invite", "team_1", "member@example.test", "--generation", "3", "--server", server.URL, "--config", configPath}
	if code := run(t.Context(), args, &output, &output); code == 0 || !strings.Contains(output.String(), "Invite step: this person is already a member") || !strings.Contains(output.String(), "pb team get") || strings.Contains(output.String(), "state changed") {
		t.Fatalf("exit=%d output=%s", code, output.String())
	}
}

// A server without a mail server sends no invitation: the inviter gets the link to pass on.
func TestTeamInviteWithoutMailGivesTheLink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"invitation_id":"invitation_1","team_id":"team_1","email":"new.member@example.test","role":"member","expires_at":"2026-12-04T00:00:00Z","generation":4,"resent":true,"url":"https://console.example.test/link#token=once"}}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	var output bytes.Buffer
	args := []string{"team", "invite", "team_1", "new.member@example.test", "--generation", "3", "--server", server.URL, "--config", configPath}
	if code := run(t.Context(), args, &output, &output); code != 0 || !strings.Contains(output.String(), "sends no email") || !strings.Contains(output.String(), "https://console.example.test/link#token=once\n") || strings.Contains(output.String(), "re-sent") {
		t.Fatalf("exit=%d output=%s", code, output.String())
	}
}

// Inviting someone whose invitation is pending re-sends it, and says so.
func TestTeamInviteSaysWhenItReSentAPendingInvitation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"invitation_id":"invitation_1","team_id":"team_1","account_id":"","role":"member","expires_at":"2026-12-04T00:00:00Z","generation":4,"resent":true}}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	var output bytes.Buffer
	args := []string{"team", "invite", "team_1", "new.member@example.test", "--generation", "3", "--server", server.URL, "--config", configPath}
	if code := run(t.Context(), args, &output, &output); code != 0 || !strings.Contains(output.String(), "Invitation re-sent to new.member@example.test") {
		t.Fatalf("exit=%d output=%s", code, output.String())
	}
}

// F12-01: deleting a team that still has a subscription says what to do, not "state changed".
func TestTeamDeleteWithActiveSubscriptionSaysHowToProceed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "team_subscription_active", "message": "Cancel the team subscription."}})
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	var out bytes.Buffer
	code := run(t.Context(), []string{"team", "delete", "team_1", "--generation", "3", "--yes", "--server", server.URL, "--config", configPath}, &out, &out)
	if code == 0 || !strings.Contains(out.String(), "active subscription") || !strings.Contains(out.String(), "Billing") || strings.Contains(out.String(), "state changed") {
		t.Fatalf("code=%d output=%q", code, out.String())
	}
}

// The owner of a suspended team reads who can delete it.
func TestDeletingASuspendedTeamSaysWhoCan(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"team_suspended","message":"This team is suspended. Contact support."}}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	var output bytes.Buffer
	code := run(t.Context(), []string{"team", "delete", "team_1", "--generation", "3", "--yes", "--server", server.URL, "--config", configPath}, &output, &output)
	if text := output.String(); code == 0 || !strings.Contains(text, "Only support can delete a suspended team.") || !strings.Contains(text, `Team "team_1" is suspended.`) {
		t.Fatalf("exit=%d output=%q", code, text)
	}
}

// F12-06: a change refused with team_suspended names the team and directs the user to support.
func TestSuspendedTeamRefusalContactsSupport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if teamFixtureUpdatePolicy(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"team_suspended","message":"This team is suspended. Contact support."}}`))
	}))
	defer server.Close()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	writeTestProfile(t, dir, configPath, server.URL)
	for name, args := range map[string][]string{
		"invite":  {"team", "invite", "team_1", "new.member@example.test", "--generation", "3"},
		"machine": {"team", "machine", "share", "team_1", "machine_1", "--generation", "3"},
		"json":    {"team", "invite", "team_1", "new.member@example.test", "--generation", "3", "--json"},
	} {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			code := run(t.Context(), append(args, "--server", server.URL, "--config", configPath), &output, &output)
			text := strings.ReplaceAll(output.String(), `\"`, `"`)
			if code == 0 || !strings.Contains(text, `Team "team_1" is suspended. Contact support.`) || strings.Contains(text, "restore billing") || strings.Contains(text, "Refresh it and try again") {
				t.Fatalf("exit=%d output=%q", code, text)
			}
		})
	}
}
