package mobile

import (
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// Every list takes the same page size, search and machine, and refuses what the server refuses (limit 1-200, q at most
// 160 characters) with one sentence for the person.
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
		"long search":   {"q": strings.Repeat("é", 161)},
	} {
		if _, _, err := args.listFilters(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, _, err := (arguments{"q": strings.Repeat("é", 160)}).listFilters(); err != nil {
		t.Errorf("a 160 character search was refused: %v", err)
	}
}

// A list asks the server for nothing the person could not name, and a signed-out core says so rather than calling.
func TestListsRefuseBadArgumentsAndSignedOut(t *testing.T) {
	c := testCore(t)
	for method, args := range map[string]string{
		"terminals.list": `{"offset":-1}`,
		"previews.list":  `{"state":"bogus"}`,
		"tunnels.list":   `{"limit":500}`,
	} {
		if _, err := c.Call(method, args); err == nil || !strings.Contains(err.Error(), "invalid_request") {
			t.Errorf("%s %s = %v, want invalid_request", method, args, err)
		}
	}
	if _, err := c.Call("previews.list", `{}`); err == nil || !strings.Contains(err.Error(), "signed_out") {
		t.Errorf("a signed-out previews.list = %v, want signed_out", err)
	}
}

func TestTerminalRowsKeepWhatTheListShows(t *testing.T) {
	var s api.SharedTerminalSession
	s.ID, s.Name, s.Machine, s.State, s.StartedIn, s.ForegroundProcess = "ts_1", "swift-fox", "Homelab", "running", "/home/dev", "vim"
	s.Target.MachineID = "mch_1"
	s.CreatedAt = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rows := terminalRows([]api.SharedTerminalSession{s})
	row := rows[0]
	if row["machineId"] != "mch_1" || row["folder"] != "/home/dev" || row["running"] != "vim" || row["shared"] != true || row["createdAt"] != "2026-12-01T10:00:00Z" {
		t.Fatalf("row = %v", row)
	}
	if _, ok := row["lastActiveAt"]; ok {
		t.Fatal("a session never used got a last-used time")
	}
}
