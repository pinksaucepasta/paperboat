package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

// knownHome opens Home's data over a server that answers only once release is closed, with status, and a service that
// holds one machine.
func knownHome(t *testing.T, status int, health ...localapi.HealthItem) (command *cobra.Command, home *homeData, release chan struct{}) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	release = make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		page := map[string]any{"limit": limit, "offset": 0, "total": 1, "next_offset": nil}
		answer := map[string]any{"data": []any{}}
		switch {
		case status != http.StatusOK:
			w.WriteHeader(status)
			answer = map[string]any{"error": map[string]any{"code": "unauthorized", "message": "refused"}}
		case r.URL.Path == "/v1/machines":
			answer["data"] = map[string]any{"items": []any{testMachine("machine_destination", "renamed", false)}, "pagination": page}
		case r.URL.Path == "/v1/terminal-sessions":
			answer["data"] = map[string]any{"sessions": []any{map[string]any{"id": "s1", "name": "deploy", "state": "running", "target": map[string]any{"machine_id": "machine_destination", "name": "renamed"}}}, "pagination": page}
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	client := api.New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	ctx, cancel := context.WithCancel(withDaemonSnapshot(t, localapi.Snapshot{Machines: []localapi.MachineStatus{readableMachine()}, Health: health}))
	t.Cleanup(cancel)
	command = (&menuScript{t: t}).command(ctx)
	command.SetContext(withDependencies(command.Context(), defaultHomeDependencies, func(d *homeDependencies) {
		d.backend = func(*cobra.Command) (*api.Client, error) { return client, nil }
	}))
	return command, newHomeData(command, nil, false), release
}

// Home waited for the server's machine list (0.7 s) before it showed a machine the service holds.
func TestHomeDrawsTheServicesMachinesBeforeTheServerAnswers(t *testing.T) {
	command, home, release := knownHome(t, http.StatusOK)
	first := homeMenu(command, home, false, "")
	if row := first.Items[0]; row.ID != "machine:machine_destination" || row.Title != "destination" || row.Description != "Online · Linux" || first.Selected != row.ID {
		t.Fatalf("first row = %+v, selected %q", row, first.Selected)
	}
	if machine := home.snapshot().machines[0]; terminalHostError(machine) != nil || !machine.CanManage || machine.PolicyOff("terminal") {
		t.Fatalf("the drawn machine cannot be opened: %+v", machine)
	}
	close(release)
	rows, err := first.Refresh(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The server's answer replaces every row; the session that arrives above does not take the cursor's row away.
	if ids := itemIDs(rows)[:2]; !slices.Equal(ids, []string{"session:machine_destination:s1", first.Selected}) || rows[1].Title != "renamed" || !strings.HasPrefix(rows[1].Description, "Offline") {
		t.Fatalf("rows = %+v", rows[:2])
	}
}

// A service that cannot reach Paperboat says so: Home calls its rows old at once, not when the request gives up.
func TestHomeSaysAtOnceThatTheServicesRowsAreOld(t *testing.T) {
	command, home, _ := knownHome(t, http.StatusOK, localapi.HealthItem{Code: "control_plane_unavailable"})
	menu := homeMenu(command, home, false, "")
	if _, err := menu.Refresh(t.Context()); err == nil || menu.Items[0].ID != "machine:machine_destination" {
		t.Fatalf("err=%v, first row %+v", err, menu.Items[0])
	}
}

// The service's rows must not hide that the server refused this person.
func TestHomeOffersSignInOverTheServicesRows(t *testing.T) {
	command, home, release := knownHome(t, http.StatusUnauthorized)
	close(release)
	rows, err := homeMenu(command, home, false, "").Refresh(t.Context())
	if err != nil || rows[0].ID != "login" {
		t.Fatalf("err=%v, rows %+v", err, rows)
	}
}
