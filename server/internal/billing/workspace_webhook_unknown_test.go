package billing_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/billing"
)

// A renewal for a subscription no workspace owns (prod 12-05..12-13: teams from before the database was rebuilt) is
// recorded and acknowledged; an unmapped price on a known workspace is not, because dropping it loses a paid plan.
func TestWorkspaceWebhookUnknownSubscriptionAckedUnmappedPriceRetried(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	user := "usr_unknown_" + x
	insertUser(t, store, user, user+"@example.test")
	t.Cleanup(func() {
		bg := context.Background()
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.stripe_events WHERE id LIKE $1`, "evt_%"+x)
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE id=$1`, "personal:"+user)
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, user)
	})
	fake := &workspaceStripeFake{}
	service := billing.NewWorkspaceService(store, fake, "workspace-test-key")
	webhook := func(id, sub string) (bool, error) {
		t.Helper()
		event, err := billing.ParseStripeWebhook([]byte(fmt.Sprintf(`{"id":%q,"type":"customer.subscription.updated","data":{"object":{"id":%q,"object":"subscription"}}}`, id, sub)))
		if err != nil {
			t.Fatal(err)
		}
		return service.HandleWebhook(ctx, event)
	}
	recorded := func(id string) bool {
		t.Helper()
		var ok bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.stripe_events WHERE id=$1)`, id).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}

	fake.sub = billing.StripeSubscription{ID: "sub_orphan_" + x, CustomerID: "cus_orphan_" + x, PriceID: "price_any_" + x, ItemID: "si_" + x, Status: "active",
		CheckoutOperation: "team-create:operation_gone_" + x, Quantity: 3, PeriodStart: time.Unix(1700000000, 0).UTC(), PeriodEnd: time.Unix(1702592000, 0).UTC()}
	if processed, err := webhook("evt_orphan_"+x, fake.sub.ID); err != nil || !processed || !recorded("evt_orphan_"+x) {
		t.Fatalf("orphan subscription processed=%v err=%v recorded=%v", processed, err, recorded("evt_orphan_"+x))
	}
	if processed, err := webhook("evt_orphan_"+x, fake.sub.ID); err != nil {
		t.Fatalf("orphan redelivery processed=%v err=%v", processed, err)
	}

	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.billing_workspaces(id,user_id,provider_customer_id,provider_subscription_id,state) VALUES($1,$2,$3,$4,'active')`,
		"personal:"+user, user, "cus_known_"+x, "sub_known_"+x); err != nil {
		t.Fatal(err)
	}
	fake.sub.ID, fake.sub.CustomerID, fake.sub.CheckoutOperation = "sub_known_"+x, "cus_known_"+x, ""
	if processed, err := webhook("evt_unmapped_"+x, fake.sub.ID); err == nil || processed || recorded("evt_unmapped_"+x) {
		t.Fatalf("unmapped price processed=%v err=%v recorded=%v", processed, err, recorded("evt_unmapped_"+x))
	}
}
