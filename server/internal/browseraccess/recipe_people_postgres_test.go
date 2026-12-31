package browseraccess

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

func (f *privatePolicyFixture) recipePeople(account, id string, machine bool, people ...string) error {
	return f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockReads(ctx, tx); err != nil {
			return err
		}
		return SetRecipePeopleTx(ctx, tx, audit.NewWriter(f.store), account, id, people, machine, f.now)
	})
}

// A recipe's people get in, and whoever its next version leaves out is out at once, also of a page they have open and while
// the tunnel is paused.
func TestRecipePeoplePostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	id, route, host := f.tunnel("recipe", "private")
	if err := f.recipePeople(f.other, id, true, "guest@partner.test"); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("somebody without a right to the tunnel let people in: %v", err)
	}
	if err := f.recipePeople(f.owner, id, true, "guest@partner.test", "*@company.test"); err != nil {
		t.Fatal(err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: true, f.domain: true, f.other: false})
	token, err := f.signIn(f.domain, host)
	if err != nil {
		t.Fatal(err)
	}
	open := AuthorizeRequest{Token: token, Host: host, ResourceKind: "tunnel", ResourceID: id, RouteID: route}
	if _, err := f.svc.Authorize(f.ctx, open); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.tunnels SET desired_state='paused' WHERE id=$1`, id)
	if err := f.recipePeople(f.owner, id, false, "guest@partner.test"); err != nil {
		t.Fatalf("a paused tunnel kept its list: %v", err)
	}
	f.exec(`UPDATE paperboat.tunnels SET desired_state='active' WHERE id=$1`, id)
	if _, err := f.svc.Authorize(f.ctx, open); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("somebody taken off kept their open page: %v", err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: true, f.domain: false})
	if err := f.recipePeople(f.owner, id, false); err != nil {
		t.Fatal(err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.listed: false, f.domain: false})
}

// The recipe's people pass the team's own rules too: the list never adds somebody they refuse.
func TestRecipePeopleOnlyNarrowATeamsRulesPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	team := f.paidTeam("recipe", f.domain)
	id, _, host := f.tunnelOwned("reciteam", "private", team)
	f.bind(team, "tunnel", id, f.domain)
	if err := f.recipePeople(f.owner, id, true, "guest@partner.test", "*@company.test"); err != nil {
		t.Fatal(err)
	}
	f.admits(host, map[string]bool{f.owner: true, f.domain: true, f.listed: false})
}
