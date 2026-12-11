package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

// sshConnectInfo is a pure field mapping shared by the ssh, server-answer and
// Windows paths. Every input field carries a distinct sentinel (and the
// descriptor carries extra fields that must not be copied), so a swapped
// field — token for access session, QUIC for WSS, root for environment id —
// fails here instead of only showing up as a wrong login on a real machine.
func TestCovR2SSHConnectInfo(t *testing.T) {
	machine := api.UserMachine{
		ID:                     "covr2ssh-machine-id",
		Alias:                  "covr2ssh-machine-alias",
		State:                  "covr2ssh-machine-state",
		InstallationGeneration: 42,
		EnvironmentID:          "covr2ssh-machine-environment-id",
		WorkspaceRoot:          "/covr2ssh-machine-workspace-root",
	}
	descriptor := api.SSHDescriptor{
		OperationID: "covr2ssh-operation-id",
		ExpiresAt:   time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC),
		Environment: api.Environment{
			ID:         "covr2ssh-environment-id",
			Kind:       "covr2ssh-environment-kind",
			ResourceID: "covr2ssh-environment-resource-id",
			Alias:      "covr2ssh-environment-alias",
			State:      "covr2ssh-environment-state",
			Root:       "/covr2ssh-environment-root",
		},
		Endpoints: api.TerminalEndpoints{
			QUIC: "quic://covr2ssh-quic.example.test:443",
			WSS:  "wss://covr2ssh-wss.example.test/v1/runtime",
		},
		Auth: api.AuthMaterial{
			Method:          "covr2ssh-auth-method",
			Ticket:          "covr2ssh-auth-ticket",
			Token:           "covr2ssh-auth-token",
			ExpiresAt:       time.Date(2031, 3, 4, 5, 6, 7, 123456789, time.UTC),
			Scopes:          []string{"covr2ssh-scope-a", "covr2ssh-scope-b"},
			AccessSessionID: "covr2ssh-access-session-id",
		},
	}

	got := sshConnectInfo(machine, descriptor, "covr2ssh-selected-workspace", "covr2ssh-login-user")

	want := resolver.ConnectInfo{
		Workspace:         "covr2ssh-selected-workspace",
		TargetKind:        "machine",
		MachineID:         "covr2ssh-machine-id",
		Machine:           "covr2ssh-machine-alias",
		MachineState:      "covr2ssh-machine-state",
		MachineGeneration: 42,
		TunnelTarget:      "wss://covr2ssh-wss.example.test/v1/runtime",
		Terminal: &resolver.TerminalTarget{
			LoginUser:     "covr2ssh-login-user",
			Protocol:      "paperboat.ssh.v1",
			EnvironmentID: "covr2ssh-environment-id",
			QUICEndpoint:  "quic://covr2ssh-quic.example.test:443",
			WSSEndpoint:   "wss://covr2ssh-wss.example.test/v1/runtime",
			Auth: resolver.AuthTarget{
				Method:     "covr2ssh-auth-method",
				Token:      "covr2ssh-auth-token",
				ExpiresAt:  "2031-03-04T05:06:07.123456789Z",
				Scopes:     []string{"covr2ssh-scope-a", "covr2ssh-scope-b"},
				ResourceID: "covr2ssh-access-session-id",
			},
			CWD: "/covr2ssh-environment-root",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sshConnectInfo() = %+v (terminal %+v), want %+v (terminal %+v)", got, got.Terminal, want, want.Terminal)
	}
}
