package billing_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
)

// EnsureSeats pays once for a seat however often and however parallel it is called, and buys again what was missing again.
func TestEnsureSeatsPaysOncePerSeat(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	owner, team := "usr_ens_"+x, "seat-ensure-"+x
	insertUser(t, store, owner, owner+"@example.test")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team, owner)
	code, price := "seat-ensure-plan-"+x, "price_seat_ensure_"+x
	exec(`INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active) VALUES($1,$1,'stripe',$1,$2,'team_subscription','{}',true)`, code, price)
	start, end := time.Now().Add(-time.Hour).UTC().Truncate(time.Second), time.Now().Add(30*24*time.Hour).UTC().Truncate(time.Second)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,provider_subscription_id,provider_item_id,provider_customer_id,product_code,period_start,period_end) VALUES('ensure:'||$1,$1,'active',2,'sub_'||$1,'si_'||$1,'cus_'||$1,$2,$3,$4)`, team, code, start, end)
	sub := billing.StripeSubscription{ID: "sub_" + team, CustomerID: "cus_" + team, ItemID: "si_" + team, PriceID: price, Status: "active", Quantity: 2, PeriodStart: start, PeriodEnd: end}
	fake := &membershipStripeFake{subs: map[string]billing.StripeSubscription{sub.ID: sub}, fail: map[string]bool{}, decline: map[string]bool{}, updates: map[string]int{}}
	service := billing.NewWorkspaceService(store, fake, "ensure-seat-test-key")
	// seats are what the team pays for, charges how often Stripe changed something.
	is := func(what string, seats, charges int) {
		t.Helper()
		w, err := service.Overview(ctx, owner, team)
		if err != nil || w.Quantity != seats || fake.subs[sub.ID].Quantity != seats || fake.updates[sub.ID] != charges {
			t.Fatalf("%s: %d seats, %d at Stripe, %d charges, want %d and %d (%v)", what, w.Quantity, fake.subs[sub.ID].Quantity, fake.updates[sub.ID], seats, charges, err)
		}
	}
	for range 3 {
		if err := service.EnsureSeats(ctx, owner, team, 3); err != nil {
			t.Fatal(err)
		}
	}
	is("called three times", 3, 1)

	const callers = 6
	done := make(chan error, callers)
	for range callers {
		go func() { done <- service.EnsureSeats(ctx, owner, team, 4) }()
	}
	for range callers {
		if err := <-done; err != nil && !errors.Is(err, billing.ErrCheckoutPending) { // the caller asks again
			t.Error(err)
		}
	}
	if err := service.EnsureSeats(ctx, owner, team, 4); err != nil {
		t.Fatal(err)
	}
	is("six at once", 4, 2)

	// Stripe charged and its answer was lost: the next call finishes that purchase, also when it wants more.
	fake.fail[sub.ID] = true
	if err := service.EnsureSeats(ctx, owner, team, 5); !errors.Is(err, billing.ErrProviderOutcomeUnknown) {
		t.Fatalf("a lost answer: %v", err)
	}
	if err := service.EnsureSeats(ctx, owner, team, 5); err != nil {
		t.Fatal(err)
	}
	is("after a lost answer", 5, 3)
	fake.fail[sub.ID] = true
	if err := service.EnsureSeats(ctx, owner, team, 6); !errors.Is(err, billing.ErrProviderOutcomeUnknown) {
		t.Fatalf("a lost answer: %v", err)
	}
	if err := service.EnsureSeats(ctx, owner, team, 7); err != nil {
		t.Fatal(err)
	}
	is("more after a lost answer", 7, 5)

	// Down to three at the renewal, then up again: the old results for these numbers count for nothing.
	if _, err := service.ChangeSeats(ctx, owner, team, 3, "down"+x, nil); err != nil {
		t.Fatal(err)
	}
	if err := service.EnsureSeats(ctx, owner, team, 4); err != nil {
		t.Fatal(err)
	}
	if w, err := service.Overview(ctx, owner, team); err != nil || w.ScheduledQuantity == nil || *w.ScheduledQuantity != 4 {
		t.Fatalf("a seat that goes at the renewal: %+v %v", w, err)
	}
	exec(`UPDATE paperboat.billing_workspaces SET quantity=3,scheduled_quantity=NULL,scheduled_quantity_at=NULL WHERE team_id=$1`, team)
	renewed := fake.subs[sub.ID]
	renewed.Quantity = 3
	fake.subs[sub.ID] = renewed
	charges := fake.updates[sub.ID]
	if err := service.EnsureSeats(ctx, owner, team, 4); err != nil {
		t.Fatal(err)
	}
	is("down and up again", 4, charges+1)

	// A declined card is asked once an hour, not at every try, and the team is not blocked after it.
	fake.decline[sub.ID] = true
	for range 3 {
		if err := service.EnsureSeats(ctx, owner, team, 5); err == nil {
			t.Fatal("a declined card bought a seat")
		}
	}
	if fake.declines != 1 {
		t.Fatalf("the card was asked %d times", fake.declines)
	}
	fake.decline[sub.ID] = false
	exec(`UPDATE paperboat.billing_workspace_operations SET updated_at=updated_at-interval '2 hours' WHERE workspace_id=$1`, "ensure:"+team)
	if err := service.EnsureSeats(ctx, owner, team, 5); err != nil {
		t.Fatal(err)
	}
	is("the card works again", 5, charges+2)
}
