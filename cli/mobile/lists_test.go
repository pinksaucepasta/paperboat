//go:build linux

package mobile

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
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
		"previews.list":     `{"state":"bogus"}`,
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
	if _, err := c.Call("previews.list", `{}`); err == nil || !strings.Contains(err.Error(), "signed_out") {
		t.Errorf("a signed-out previews.list = %v, want signed_out", err)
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
	for _, err := range []error{&api.ResponseDecodeError{}, fmt.Errorf("page: %w", api.ErrPreviewLeaseInvalid), api.ErrUnsafeTunnelResponse} {
		if !asUserError(apiFailure("Paperboat could not list your previews", err), &u) || u.code != "server" {
			t.Errorf("%v = %v, want server", err, u)
		}
	}
	if !asUserError(apiFailure("Paperboat could not list your previews", errors.New("dial tcp: connection refused")), &u) || u.code != "network" {
		t.Errorf("a dial failure = %v, want network", u)
	}
}
