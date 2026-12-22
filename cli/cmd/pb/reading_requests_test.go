package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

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
	return func(w http.ResponseWriter, _ *http.Request) {
		writeAPIData(t, w, map[string]any{"items": items, "pagination": map[string]any{"limit": 50, "offset": 0, "total": len(items), "next_offset": nil}, "total": len(items)})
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
