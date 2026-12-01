package billing_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

// The billing overview's browser_sign_in_required is read in the same statement as the plan limits. It is true only for
// a personal workspace on Free: paid Pro and a running public_browser operator grant lift it, a team is never gated.
func TestOverviewBrowserSignInRequiredPostgres(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	free, pro := "usr_ng_free_"+x, "usr_ng_pro_"+x
	insertUser(t, store, free, free+"@example.test")
	insertUser(t, store, pro, pro+"@example.test")
	t.Cleanup(func() {
		bg := context.Background()
		for _, user := range []string{free, pro} {
			store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspace_grants WHERE workspace_id='personal:'||$1`, user)
			store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspace_usage_periods WHERE workspace_id='personal:'||$1`, user)
			store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE id='personal:'||$1`, user)
			store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, user)
		}
	})
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.billing_workspaces(id,user_id,product_code,state,provider_subscription_id,period_start,period_end) VALUES('personal:'||$1,$1,'pro-monthly','active','sub_'||$1,now()-interval '1 day',now()+interval '1 day')`, pro); err != nil {
		t.Fatal(err)
	}
	service := billing.NewWorkspaceService(store, nil, "")
	required := func(account, team string) bool {
		t.Helper()
		w, err := service.Overview(ctx, account, team)
		if err != nil {
			t.Fatal(err)
		}
		return w.BrowserSignInRequired
	}
	if !required(free, "") {
		t.Fatal("a Free personal workspace does not say browser sign-in is required")
	}
	if required(pro, "") {
		t.Fatal("a paid Pro workspace says browser sign-in is required")
	}
	if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		_, err := planlimits.GrantTx(ctx, tx, "operator_ng_"+x, "personal:"+free, planlimits.PublicBrowser, 1, nil, "case:test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if required(free, "") {
		t.Fatal("the public_browser grant did not lift browser sign-in")
	}
	team := newTeamGrantFixture(t, 2)
	if required(team.owner, team.team) {
		t.Fatal("a team workspace says browser sign-in is required")
	}
}
