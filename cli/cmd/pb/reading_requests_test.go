package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func readableMachine() localapi.MachineStatus {
	machine := countedMachine("account_me")
	machine.State, machine.CanManage, machine.Permissions = "online", true, []string{"terminal", "files"}
	machine.TerminalReadiness, machine.SSHUser, machine.SSHPort = "ready", "me", 22
	return machine
}

// machineReads is the requests that look a machine up.
func machineReads(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !strings.HasPrefix(name, "GET /v1/machines") })
}

func listedMachines(t *testing.T, items ...any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		writeAPIData(t, w, map[string]any{"items": items, "pagination": map[string]any{"limit": limit, "offset": 0, "total": len(items), "next_offset": nil}, "total": len(items)})
	}
}

// pb status <machine> took 1 s: it listed the machines and read the SSH target, one after the other, though the
// service's own entry holds both.
func TestStatusOfAMachineLooksNothingUpOnTheServer(t *testing.T) {
	names, _, err := runCounted(t, []localapi.MachineStatus{readableMachine()}, nil, "status", "destination")
	if err != nil || len(machineReads(names)) != 0 {
		t.Fatalf("requests=%q err=%v, want no machine lookup", names, err)
	}
}

// Which machines a team's workspace holds is the server's to say; the machine itself is then not looked up again.
func TestStatusOfATeamMachineAsksOnlyForTheTeamsList(t *testing.T) {
	names, _, err := runCounted(t, []localapi.MachineStatus{readableMachine()}, map[string]http.HandlerFunc{
		"GET /v1/machines": listedMachines(t, map[string]any{"id": "machine_destination", "alias": "destination", "state": "online", "online": true, "installation_generation": 1}),
	}, "--workspace", "team-a", "status", "destination")
	if err != nil || !slices.Equal(machineReads(names), []string{"GET /v1/machines"}) {
		t.Fatalf("requests=%q err=%v, want the team's list only", names, err)
	}
}

// runReading runs one pb command of account_me against serverURL, with what the service holds.
func runReading(t *testing.T, serverURL string, snapshot localapi.Snapshot, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root := t.TempDir()
	configPath := filepath.Join(root, "config.json")
	writeTestProfileOf(t, root, configPath, serverURL, config.Account{ID: "account_me"})
	var out, errOut bytes.Buffer
	command := newRootCommand()
	command.SetOut(&out)
	command.SetErr(&errOut)
	command.SetArgs(append([]string{"--config", configPath, "--no-customization"}, args...))
	err = command.ExecuteContext(withDaemonSnapshot(t, snapshot))
	return out.String(), errOut.String(), err
}

// The service learns by no event that a machine lost its network, so pb ls asks the server, once, while it answers.
// When it does not, the service's rows are better than an error, but none of them is called online.
func TestMachineListShowsTheLastKnownRowsOnlyWhileTheServerIsUnreachable(t *testing.T) {
	snapshot := localapi.Snapshot{Machines: []localapi.MachineStatus{readableMachine()}}
	gone := httptest.NewServer(listedMachines(t, map[string]any{"id": "machine_destination", "alias": "destination", "state": "offline", "ownership": "personal"}))
	out, errOut, err := runReading(t, gone.URL, snapshot, "ls")
	if err != nil || !strings.Contains(out, "offline") || strings.Contains(out, "online") || strings.Contains(errOut, "last known") {
		t.Fatalf("server answers: err=%v\n%s%s", err, out, errOut)
	}
	gone.Close()
	out, errOut, err = runReading(t, gone.URL, snapshot, "ls")
	if err != nil || !strings.Contains(out, "destination  was online  -          Linux") || !strings.Contains(errOut, "showing the last known state") {
		t.Fatalf("server unreachable: err=%v\n%s%s", err, out, errOut)
	}
	for _, args := range [][]string{{"ls", "--json"}, {"ls", "--q", "dest"}, {"--workspace", "team-a", "ls"}} {
		if out, _, err := runReading(t, gone.URL, snapshot, args...); err == nil {
			t.Errorf("pb %v answered from the service's copy:\n%s", args, out)
		}
	}
}

// Offering an exit node looked the machine up on the server first; the service knows its ID, and the server still
// decides whether this person may offer it.
func TestExitOfferAsksTheServerOnce(t *testing.T) {
	names, _, err := runCounted(t, []localapi.MachineStatus{readableMachine()}, map[string]http.HandlerFunc{
		"PUT /v1/machines/machine_destination/exit-node": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
	}, "exit", "offer", "destination")
	if err != nil || !slices.Equal(names, []string{"PUT /v1/machines/machine_destination/exit-node"}) {
		t.Fatalf("requests=%q err=%v, want the offer only", names, err)
	}
}

// The services answer lists only online machines, so an allowed exit node needs no second look at the machine.
func TestExitUseDoesNotReadTheMachine(t *testing.T) {
	answer := map[string]http.HandlerFunc{
		"GET /v1/client-configuration": func(w http.ResponseWriter, _ *http.Request) {
			writeAPIData(t, w, map[string]string{"version": "1", "machines_url": "https://console.example.test/machines", "console_url": "https://console.example.test", "installer_base_url": "https://install.example.test"})
		},
		"GET /v1/machine-services": func(w http.ResponseWriter, _ *http.Request) {
			writeAPIData(t, w, map[string]any{"items": []any{map[string]any{"machine_id": "machine_destination", "alias": "destination", "services": []any{}, "port_names": []any{}, "top_level_names": []any{}, "exit_node": true, "exit_workspaces": []string{"personal"}}}})
		},
	}
	names, inRow, _, err := runCountedToTheEnd(t, []localapi.MachineStatus{readableMachine()}, []int{2}, answer, "exit", "use", "destination")
	slices.Sort(names)
	if err != nil || inRow != 1 || !slices.Equal(names, []string{"GET /v1/client-configuration", "GET /v1/machine-services"}) {
		t.Fatalf("use: requests=%q in a row=%d err=%v", names, inRow, err)
	}
}
