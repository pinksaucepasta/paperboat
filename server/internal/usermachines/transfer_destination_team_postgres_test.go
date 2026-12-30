package usermachines

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// Whoever a team lets send files to its machine may make it their default there, whoever enrolled it, and only there.
func TestTransferDestinationDefaultOnATeamsMachinePostgres(t *testing.T) {
	f := newWorkspaceMachineFixture(t)
	mate := addTeammate(t, f)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(context.WithoutCancel(f.ctx), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.teamOne)
	exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.teamOne, mate)
	t.Cleanup(func() {
		exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
		exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.teamOne, f.account)
	})
	in := func(team string) context.Context {
		return workspace.WithContext(f.ctx, workspace.Scope{ID: team, TeamID: team})
	}
	personal := workspace.WithContext(f.ctx, workspace.Scope{ID: "personal"})
	may := func(when, account string) {
		t.Helper()
		if set, err := f.service.SetTransferDestinationDefault(in(f.teamOne), account, f.machine); err != nil || set.ID != f.machine {
			t.Errorf("%s, set = %q, %v", when, set.ID, err)
		}
		if got, err := f.service.TransferDestinationDefault(in(f.teamOne), account); err != nil || got.ID != f.machine {
			t.Errorf("%s, default = %q, %v", when, got.ID, err)
		}
	}
	mayNot := func(when, account string) {
		t.Helper()
		if _, err := f.service.SetTransferDestinationDefault(in(f.teamOne), account, f.machine); !errors.Is(err, ErrTransferDestinationInvalid) {
			t.Errorf("%s, set: %v, want invalid", when, err)
		}
		if got, err := f.service.TransferDestinationDefault(in(f.teamOne), account); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s, default = %q, %v, want none", when, got.ID, err)
		}
	}
	may("the enroller", f.account)
	may("a member", mate)
	for where, ctx := range map[string]context.Context{"personal": personal, "another team": in(f.teamTwo)} {
		if _, err := f.service.SetTransferDestinationDefault(ctx, f.account, f.machine); !errors.Is(err, ErrTransferDestinationInvalid) {
			t.Errorf("in %s: %v, want invalid", where, err)
		}
	}
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.teamOne, f.account)
	may("a member, the enroller left", mate)
	mayNot("the enroller who left", f.account)
	teamstest.SetMachineAccess(t, f.store, f.teamOne, f.machine, "", "terminal")
	mayNot("a member without files", mate)
}
