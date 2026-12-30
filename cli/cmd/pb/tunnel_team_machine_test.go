package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

// A tunnel command typed on a team's machine works in that team, whatever workspace pb switch selected; --workspace stays what
// it says, and a personal machine, also one shared with a team, changes nothing.
func TestTunnelCommandsOnATeamsMachineUseItsTeam(t *testing.T) {
	t.Setenv("PAPERBOAT_WORKSPACE", "")
	for name, tc := range map[string]struct {
		machineTeam, selected string
		explicit              bool
		want, notice          string
	}{
		"Personal selected":            {machineTeam: "acme", selected: "personal", want: "acme", notice: "belongs to team acme"},
		"another team selected":        {machineTeam: "acme", selected: "other", want: "acme", notice: "belongs to team acme"},
		"its own team selected":        {machineTeam: "acme", selected: "acme", want: "acme"},
		"another workspace asked for":  {machineTeam: "acme", selected: "personal", explicit: true, want: "personal"},
		"a personal machine":           {selected: "personal", want: "personal"},
		"a personal machine in a team": {selected: "other", want: "other"},
	} {
		t.Run(name, func(t *testing.T) {
			var notice bytes.Buffer
			ctx := withTunnelDependencies(t.Context(), func(d *tunnelDependencies) { d.machineID = func() (string, error) { return "machine_here", nil } })
			ctx = withWorkspaceDependencies(ctx, func(d *workspaceDependencies) { d.resolutionNotice = &notice })
			ctx = withHostDependencies(ctx, func(d *hostDependencies) {
				d.warmSnapshot = func(context.Context) (localapi.Snapshot, error) {
					return localapi.Snapshot{Machines: []localapi.MachineStatus{{ID: "machine_elsewhere", OwnerTeamID: "elsewhere"}, {ID: "machine_here", OwnerTeamID: tc.machineTeam}}}, nil
				}
			})
			ctx = context.WithValue(ctx, workspaceInvocationKey{}, tc.selected)
			if tc.explicit {
				ctx = context.WithValue(ctx, workspaceExplicitKey{}, true)
			}
			command := &cobra.Command{Use: "create"}
			command.SetContext(ctx)
			for range 2 { // a command may make its client twice; it says so once
				inThisMachinesTeam(command)
			}
			if got, err := effectiveWorkspace(command); err != nil || got != tc.want {
				t.Errorf("workspace = %q, %v, want %q", got, err, tc.want)
			}
			if got := notice.String(); tc.notice == "" && got != "" || strings.Count(got, "\n") > 1 || !strings.Contains(got, tc.notice) {
				t.Errorf("said %q", got)
			}
			// pb tunnel policy allow names a machine, which it looks for in the same workspace.
			policy := &cobra.Command{Use: "allow"}
			policy.SetContext(ctx)
			_, _ = lazyPolicyMachineID(policy, "laptop") // no server here
			if got, err := effectiveWorkspace(policy); err != nil || got != tc.want {
				t.Errorf("pb tunnel policy allow: workspace = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}
