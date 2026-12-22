package teams

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// default_access saves without asking, applies to its own workspace only, and a stored file that cannot be read is an
// error, never public.
func TestWorkspaceDefaultAccessPostgres(t *testing.T) {
	f := newPolicyFixture(t)
	team, personal := Workspace{TeamID: f.team}, Workspace{Owner: f.member}
	read := func(w Workspace) policy.DefaultAccess {
		t.Helper()
		got, err := DefaultAccess(f.ctx, f.store, w)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	public := policy.DefaultAccess{Previews: "public", Tunnels: "public"}
	if read(team) != public || read(personal) != public {
		t.Fatalf("no policy: team %+v, personal %+v", read(team), read(personal))
	}
	f.save(`{"default_access": {"previews": "private", "tunnels": "team"}}`)
	want := policy.DefaultAccess{Previews: "private", Tunnels: "team"}
	if read(team) != want || read(personal) != public {
		t.Fatalf("saved: team %+v, personal %+v", read(team), read(personal))
	}
	all := func() (out map[string]policy.DefaultAccess, err error) {
		err = f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) (err error) {
			out, err = DefaultAccessTx(ctx, tx, f.member, []string{f.team})
			return err
		})
		return out, err
	}
	if got, err := all(); err != nil || got[f.team] != want || got[""] != public {
		t.Fatalf("workspace list: %+v, %v", got, err)
	}
	f.exec(`UPDATE paperboat.workspace_policies SET source='{"default_access": "nobody"}' WHERE team_id=$1`, f.team)
	if got, err := DefaultAccess(f.ctx, f.store, team); err == nil {
		t.Fatalf("an unreadable policy answered %+v", got)
	}
	if got, err := all(); err != nil || got[f.team] != (policy.DefaultAccess{Previews: "private", Tunnels: "private"}) {
		t.Fatalf("workspace list with an unreadable policy: %+v, %v", got, err)
	}
}
