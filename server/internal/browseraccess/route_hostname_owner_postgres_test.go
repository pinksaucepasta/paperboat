package browseraccess

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Sign-in answers at exactly the names the edges publish (ingressprojection): both addresses during an address change, never
// a name that is only written in a route, and not the managed address of a workspace with only its own servers.
func TestSignInMatchesOnlyPublishedNamesPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	f.pro()
	id, route, host := f.tunnel("names", "private")
	opens := func(what, at string, want bool) {
		t.Helper()
		if _, err := f.signIn(f.owner, at); want && err != nil || !want && !errors.Is(err, ErrNotAuthorized) {
			t.Errorf("sign-in at %s = %v, want it open: %v", what, err, want)
		}
	}
	opens("the tunnel's address", host, true)

	moving := "moving-" + f.suffix + ".tunnels.example.test"
	opens("the new address before the change", moving, false)
	f.exec(`INSERT INTO paperboat.tunnel_address_holds(hostname,tunnel_id,operation_id,kind,until) VALUES($1,$2,'op_move','incoming',now()+interval '1 minute')`, moving, id)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.tunnel_address_holds WHERE tunnel_id=$1`, id)
	})
	opens("the new address during the change", moving, true)
	opens("the old address during the change", host, true)
	f.exec(`UPDATE paperboat.tunnel_address_holds SET kind='retired' WHERE hostname=$1`, moving)
	opens("an address the tunnel left", moving, false)

	foreign := "foreign-" + f.suffix + ".example.test"
	f.exec(`UPDATE paperboat.tunnel_routes SET match_type='exact',match_hostname=$2 WHERE id=$1`, route, foreign)
	opens("a name only the route claims", foreign, false)
	f.exec(`UPDATE paperboat.tunnel_routes SET match_type='managed',match_hostname=$2 WHERE id=$1`, route, host)

	ownRoute, custom := f.hostname(id, "ownname")
	f.exec(`UPDATE paperboat.tunnel_routes SET priority=1 WHERE id=$1`, ownRoute)
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		found, err := resolveResource(ctx, tx, host, "tunnel", id, "", f.now)
		if err == nil && found.route != route {
			t.Errorf("the tunnel's address resolves to route %s, want %s: the other one is only at its own hostname", found.route, route)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only',ARRAY['installation_names']::text[])`, f.owner)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.selfhost_pool_policies WHERE scope_kind='account' AND scope_id=$1`, f.owner)
	})
	opens("the managed address with own servers only", host, false)
	opens("the custom domain with own servers only", custom, true)
}
