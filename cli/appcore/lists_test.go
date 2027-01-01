//go:build linux

package appcore

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// Every list takes the same page size, search and machine, and refuses what the server refuses (limit 1-200, q at most
// 160 bytes, no NUL) with one sentence for the person.
func TestListFiltersBoundThePage(t *testing.T) {
	filters, limit, err := arguments{"machineId": "mch_1", "q": " api "}.listFilters()
	if err != nil || limit != 50 || filters.Get("machine_id") != "mch_1" || filters.Get("q") != "api" {
		t.Fatalf("defaults = %v, %d, %v", filters, limit, err)
	}
	if _, limit, err = (arguments{"limit": float64(200)}).listFilters(); err != nil || limit != 200 {
		t.Fatalf("limit 200 = %d, %v", limit, err)
	}
	for name, args := range map[string]arguments{
		"limit too big": {"limit": float64(201)},
		"negative":      {"limit": float64(-1)},
		"long search":   {"q": strings.Repeat("é", 81)}, // 162 bytes: the server counts bytes
		"NUL in search": {"q": "a\x00b"},
		"huge limit":    {"limit": float64(1 << 32)},
	} {
		if _, _, err := args.listFilters(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, _, err := (arguments{"q": strings.Repeat("é", 80)}).listFilters(); err != nil {
		t.Errorf("a 160 byte search was refused: %v", err)
	}
}

// A list asks the server for nothing the person could not name, and a signed-out core says so rather than calling.
func TestListsRefuseBadArgumentsAndSignedOut(t *testing.T) {
	c := testCore(t)
	for method, args := range map[string]string{
		"terminals.list":    `{"offset":-1}`,
		"tunnels.list":      `{"limit":500}`,
		"terminals.details": `{"ids":[1]}`,
	} {
		if _, err := c.Call(method, args); err == nil || !strings.Contains(err.Error(), "invalid_request") {
			t.Errorf("%s %s = %v, want invalid_request", method, args, err)
		}
	}
	if _, err := c.Call("terminals.list", `{"offset":4294967296}`); err == nil || !strings.Contains(err.Error(), "invalid_request") {
		t.Errorf("an offset past the server's maximum = %v, want invalid_request", err)
	}
	if _, err := c.Call("tunnels.list", `{}`); err == nil || !strings.Contains(err.Error(), "signed_out") {
		t.Errorf("a signed-out tunnels.list = %v, want signed_out", err)
	}
}

func TestTerminalRowsKeepWhatTheListShows(t *testing.T) {
	var s api.SharedTerminalSession
	s.ID, s.Name, s.Machine, s.State = "ts_1", "swift-fox", "Homelab", "running"
	s.Target.MachineID = "mch_1"
	s.CreatedAt = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rows := terminalRows([]api.SharedTerminalSession{s})
	row := rows[0]
	if row["machineId"] != "mch_1" || row["shared"] != true || row["createdAt"] != "2026-12-01T10:00:00Z" {
		t.Fatalf("row = %v", row)
	}
	if _, ok := row["lastActiveAt"]; ok {
		t.Fatal("a session never used got a last-used time")
	}
	if row["state"] != "running" {
		t.Fatalf("state = %v, want running while nobody is in it", row["state"])
	}
	s.InUse = true
	if state := terminalRows([]api.SharedTerminalSession{s})[0]["state"]; state != "attached" {
		t.Fatalf("state = %v, want attached before the machine answers", state)
	}
}

func TestTerminalDetailRowsSayWhatTheMachineSaid(t *testing.T) {
	rows := terminalDetailRows(map[string]terminaldetails.Session{
		"ts_1": {Title: "notes", CurrentDirectory: "/srv", ForegroundProcess: "vim", Participants: &[]terminaldetails.Participant{{AttachmentID: "a"}}},
		"ts_2": {ForegroundProcess: "bash", StartedIn: "/home/dev"},
	})
	if row := rows["ts_1"].(map[string]any); row["title"] != "notes" || row["folder"] != "/srv" || row["running"] != "vim" || row["attached"] != 1 {
		t.Fatalf("row = %v", row)
	}
	if rows["ts_2"].(map[string]any)["folder"] != "/home/dev" {
		t.Fatal("a terminal that did not say where it is does not show where it started")
	}
	if _, told := rows["ts_2"].(map[string]any)["attached"]; told {
		t.Fatal("a machine that did not say who is attached was read as nobody")
	}
}

// An answer the app cannot use is the server's fault, not the connection's: it must not tell the person to check Wi-Fi.
func TestAPIFailureCallsAnInvalidAnswerServer(t *testing.T) {
	var u *userError
	for _, err := range []error{&api.ResponseDecodeError{}, fmt.Errorf("page: %w", api.ErrTunnelLeaseInvalid), api.ErrUnsafeTunnelResponse} {
		if !asUserError(apiFailure("Paperboat could not list your tunnels", err), &u) || u.code != "server" {
			t.Errorf("%v = %v, want server", err, u)
		}
	}
	if !asUserError(apiFailure("Paperboat could not list your tunnels", errors.New("dial tcp: connection refused")), &u) || u.code != "network" {
		t.Errorf("a dial failure = %v, want network", u)
	}
}

// The one list has the lasting and the temporary tunnels as rows of one shape.
func TestTunnelRows(t *testing.T) {
	ends, two := time.Now().UTC().Add(time.Hour).Truncate(time.Second), 2
	var web, game api.Tunnel
	web.AccountID, game.AccountID = "acct_me", "acct_me"
	web.ID, web.Name, web.StableEndpoint, web.DesiredState, web.SummaryCode, web.AccessMode, web.AllowedViewers = "tun_1", "web", "https://web.example.test", "active", "ready", "private", &two
	web.CreatedByHostID, web.Target, web.ExpiresAt = "mch_1", &tunnelv1.Target{Scheme: "http", Address: "127.0.0.1:3000"}, &ends
	game.StableEndpoint, game.DesiredState, game.AccessMode, game.Target = "game.example.test:24567", "paused", "public", &tunnelv1.Target{Scheme: "udp", Address: "127.0.0.1:19132"}
	game.PausedByPlan = true
	var lease api.Tunnel
	lease.AccountID = "acct_me"
	lease.ID, lease.Name, lease.StableEndpoint, lease.DesiredState, lease.AccessMode, lease.EffectiveAccess, lease.CreatedByHostID = "tun_2", "p", "https://p.example.test", "active", "public", tunnelv1.EffectiveAccessSignInFree, "mch_2"
	lease.Lease = &tunnelv1.Lease{State: "origin_unavailable"}
	for name, tc := range map[string]struct {
		row  api.Tunnel
		want map[string]any
	}{
		"web":       {web, map[string]any{"name": "web", "url": "https://web.example.test", "target": "127.0.0.1:3000", "status": "ready", "machineId": "mch_1", "access": "people", "endsAt": ends.Format(time.RFC3339)}},
		"udp":       {game, map[string]any{"url": "game.example.test:24567", "state": "paused", "pausedByPlan": true, "access": "anyoneAddress"}},
		"temporary": {lease, map[string]any{"id": "tun_2", "name": "", "state": "active", "status": "origin_unavailable", "machineId": "mch_2", "access": "me"}},
	} {
		got := tunnelRow(tc.row, false, "acct_me")
		for key, want := range tc.want {
			if got[key] != want {
				t.Errorf("%s: %s = %v, want %v", name, key, got[key], want)
			}
		}
	}
	for rules, want := range map[bool]string{false: "me", true: "rules"} {
		web.AllowedViewers, web.OpenToAccessRules = nil, rules
		if got := tunnelRow(web, false, "acct_me")["access"]; got != want {
			t.Errorf("a private tunnel without a list, open to access rules %v: %v, want %s", rules, got, want)
		}
	}
	web.AllowedViewers, web.OpenToAccessRules = nil, false
	for name, tc := range map[string]struct{ account, team, maker, want string }{
		"somebody else's":             {"acct_other", "", "acct_other", "owner"},
		"mine on a team's machine":    {"acct_adder", "acme", "acct_me", "me"},
		"a colleague's in the team":   {"acct_me", "acme", "acct_other", "owner"}, // I only added the machine
		"one the team's machine made": {"acct_me", "acme", "mch_1", "owner"},
	} {
		web.AccountID, web.OwnerTeamID, web.CreatedByActorID = tc.account, tc.team, tc.maker
		if got := tunnelRow(web, false, "acct_me")["access"]; got != tc.want {
			t.Errorf("%s: %v can open it, want %s", name, got, tc.want)
		}
	}
	past := time.Now().Add(-time.Minute)
	web.ExpiresAt, web.PausedByPlan = &past, true
	if got := tunnelRow(web, false, "acct_me"); got["state"] != "ended" || got["pausedByPlan"] == true { // in the open list until it is read again
		t.Errorf("a tunnel past its end is %v", got)
	}
	lost := lease
	lost.Lease = &tunnelv1.Lease{State: "owner_disconnected"}
	if got := tunnelRow(lost, false, "acct_me")["state"]; got != "ended" {
		t.Errorf("a temporary tunnel whose owner disconnected is %v", got)
	}
	// A shared file's target is its id in the Inbox, which says nothing to anyone.
	lease.Target = &tunnelv1.Target{Scheme: "file", Address: "0123456789abcdef"}
	if got := tunnelRow(lease, false, "acct_me"); got["target"] != "" || got["files"] != true {
		t.Errorf("a shared file's row = %v, want files and no target", got)
	}
	for state, want := range map[string]string{"ready": "ready", "connecting": "starting"} {
		if got := leaseStatus(state); got != want {
			t.Errorf("leaseStatus(%s) = %s, want %s", state, got, want)
		}
	}
	if row := tunnelRow(lease, true, "acct_me"); row["state"] != "ended" || row["url"] != lease.StableEndpoint {
		t.Errorf("ended row = %v", row)
	}
}
