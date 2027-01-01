package billing_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
)

type seatTeam struct {
	owner, team, x string
	fake           *membershipStripeFake
	service        *billing.WorkspaceService
	exec           func(string, ...any)
}

// newSeatTeam is a paid team of one with seats seats.
func newSeatTeam(t *testing.T, seats int) seatTeam {
	t.Helper()
	store, ctx, x := testStore(t), context.Background(), fmt.Sprint(time.Now().UnixNano())
	f := seatTeam{owner: "usr_shown_" + x, team: "seat-shown-" + x, x: x}
	insertUser(t, store, f.owner, f.owner+"@example.test")
	f.exec = func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, f.team, f.owner)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.team, f.owner)
	code, price := "shown-plan-"+x, "price_shown_"+x
	f.exec(`INSERT INTO paperboat.billing_products(id,code,provider,provider_product_id,provider_price_id,catalog_type,catalog_ref,active) VALUES($1,$1,'stripe',$1,$2,'team_subscription','{}',true)`, code, price)
	start, end := time.Now().Add(-2*time.Hour).UTC().Truncate(time.Second), time.Now().Add(24*time.Hour).UTC().Truncate(time.Second)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,provider_subscription_id,provider_item_id,provider_customer_id,product_code,period_start,period_end) VALUES('team:'||$1,$1,'active',$5,'sub_'||$1,'si_'||$1,'cus_'||$1,$2,$3,$4)`, f.team, code, start, end, seats)
	sub := billing.StripeSubscription{ID: "sub_" + f.team, CustomerID: "cus_" + f.team, ItemID: "si_" + f.team, PriceID: price, Status: "active", Quantity: seats, PeriodStart: start, PeriodEnd: end}
	f.fake = &membershipStripeFake{subs: map[string]billing.StripeSubscription{sub.ID: sub}, fail: map[string]bool{}, updates: map[string]int{}, decline: map[string]bool{}}
	f.service = billing.NewWorkspaceService(store, f.fake, "seat-shown-test-key")
	return f
}

// A purchase never costs more than was shown, never buys on top of what somebody else bought, and never becomes a removal.
func TestSeatPurchaseHoldsToWhatWasShown(t *testing.T) {
	f, ctx := newSeatTeam(t, 2), context.Background()
	shown, err := f.service.PreviewSeats(ctx, f.owner, f.team, 3)
	if err != nil || shown.SeatsBought != 2 || shown.ProductCode != "shown-plan-"+f.x {
		t.Fatalf("preview=%+v err=%v", shown, err)
	}
	for name, change := range map[string]func(*billing.SeatPreview){
		"price rose":       func(p *billing.SeatPreview) { p.AmountDueNow-- },
		"next price rose":  func(p *billing.SeatPreview) { p.NextInvoiceAmount-- },
		"other plan":       func(p *billing.SeatPreview) { p.ProductCode = "team-month" },
		"other date":       func(p *billing.SeatPreview) { p.NextInvoiceAt = p.NextInvoiceAt.AddDate(1, 0, 0) },
		"other currency":   func(p *billing.SeatPreview) { p.Currency = "eur" },
		"other seat count": func(p *billing.SeatPreview) { p.SeatsBought = 1 },
		"old":              func(p *billing.SeatPreview) { p.PricedAt -= 3601 },
		"to come":          func(p *billing.SeatPreview) { p.PricedAt += 60 },
	} {
		stale := shown
		change(&stale)
		if _, err := f.service.ChangeSeats(ctx, f.owner, f.team, 3, name+f.x, &stale); !errors.Is(err, billing.ErrSeatsChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Somebody else buys up to 5 first: 3 would now be a planned removal.
	if _, err := f.service.ChangeSeats(ctx, f.owner, f.team, 5, "other"+f.x, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.ChangeSeats(ctx, f.owner, f.team, 3, "late"+f.x, &shown); !errors.Is(err, billing.ErrSeatsChanged) {
		t.Errorf("late buyer: %v", err)
	}
	w, err := f.service.Overview(ctx, f.owner, f.team)
	if err != nil || w.Quantity != 5 || w.ScheduledQuantity != nil || f.fake.updates["sub_"+f.team] != 1 {
		t.Fatalf("workspace=%+v updates=%v err=%v", w, f.fake.updates, err)
	}
	// Cheaper than shown is fine, and a replay asks nothing again.
	if shown, err = f.service.PreviewSeats(ctx, f.owner, f.team, 6); err != nil {
		t.Fatal(err)
	}
	shown.AmountDueNow++
	for range 2 {
		if _, err := f.service.ChangeSeats(ctx, f.owner, f.team, 6, "buy"+f.x, &shown); err != nil {
			t.Fatal(err)
		}
	}
	if f.fake.updates["sub_"+f.team] != 2 {
		t.Fatalf("updates=%v", f.fake.updates)
	}
}

// A declined card after a planned removal is a failed payment: the plan is put back, and a new key tries again at once.
func TestDeclinedSeatPurchaseKeepsThePlannedRemoval(t *testing.T) {
	f, ctx := newSeatTeam(t, 3), context.Background()
	sub := "sub_" + f.team
	planned := func(want int) {
		t.Helper()
		w, err := f.service.Overview(ctx, f.owner, f.team)
		if err != nil || w.Quantity != 3 || (want == 0) != (w.ScheduledQuantity == nil) || want != 0 && *w.ScheduledQuantity != want || (want == 0) != (f.fake.subs[sub].ScheduleID == "") {
			t.Fatalf("want %d planned: %+v at Stripe %+v err=%v", want, w, f.fake.subs[sub], err)
		}
	}
	if _, err := f.service.ChangeSeats(ctx, f.owner, f.team, 2, "reduce"+f.x, nil); err != nil {
		t.Fatal(err)
	}
	planned(2)
	f.fake.decline[sub] = true
	var api billing.StripeAPIError
	_, err := f.service.ChangeSeats(ctx, f.owner, f.team, 4, "declined"+f.x, nil)
	if !errors.As(err, &api) || api.StatusCode != 402 || errors.Is(err, billing.ErrProviderOutcomeUnknown) || errors.Is(err, billing.ErrSeatReductionGone) {
		t.Fatalf("declined: %v", err)
	}
	planned(2)
	// Stripe refuses the plan this time: it is gone on both sides, and the owner is told.
	f.fake.refuseReductions = true
	if _, err = f.service.ChangeSeats(ctx, f.owner, f.team, 4, "again"+f.x, nil); !errors.Is(err, billing.ErrSeatReductionGone) || !errors.As(err, &api) {
		t.Fatalf("declined without the plan: %v", err)
	}
	planned(0)
	f.fake.decline[sub] = false
	if _, err = f.service.ChangeSeats(ctx, f.owner, f.team, 4, "paid"+f.x, nil); err != nil || f.fake.subs[sub].Quantity != 4 {
		t.Fatalf("new try: %v %+v", err, f.fake.subs[sub])
	}
}

// Two rounded lines can cost a cent more a second later: the purchase is priced at the second that was shown.
func TestSeatPurchaseCostsTheCentShown(t *testing.T) {
	f, ctx := newSeatTeam(t, 2), context.Background()
	first := int64(0)
	f.fake.price = func(in billing.SeatChange) int64 {
		if first == 0 {
			first = in.ProrationAt
		}
		if in.ProrationAt != first {
			return 751
		}
		return 750
	}
	shown, err := f.service.PreviewSeats(ctx, f.owner, f.team, 3)
	if err != nil || shown.AmountDueNow != 750 || shown.PricedAt != first {
		t.Fatalf("preview=%+v err=%v", shown, err)
	}
	time.Sleep(1100 * time.Millisecond)
	if later, err := f.service.PreviewSeats(ctx, f.owner, f.team, 3); err != nil || later.AmountDueNow != 751 {
		t.Fatalf("a second later: %+v %v", later, err)
	}
	paid, err := f.service.ChangeSeats(ctx, f.owner, f.team, 3, "cent"+f.x, &shown)
	if err != nil || paid.AmountDueNow != 750 || f.fake.reductions[0].ProrationAt != shown.PricedAt {
		t.Fatalf("paid=%+v err=%v", paid, err)
	}
	// A price from before the present period is not one of it.
	if shown, err = f.service.PreviewSeats(ctx, f.owner, f.team, 4); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.billing_workspaces SET period_start=now()+interval '1 second' WHERE team_id=$1`, f.team)
	if _, err = f.service.ChangeSeats(ctx, f.owner, f.team, 4, "renewed"+f.x, &shown); !errors.Is(err, billing.ErrSeatsChanged) {
		t.Fatalf("priced before the period: %v", err)
	}
}

// Two people buy at the same moment from the same price: one buys, the other is asked again.
func TestTwoSeatPurchasesAtOnce(t *testing.T) {
	f, ctx := newSeatTeam(t, 2), context.Background()
	start, outcomes := make(chan struct{}), make(chan error, 2)
	for _, quantity := range []int{3, 4} {
		shown, err := f.service.PreviewSeats(ctx, f.owner, f.team, quantity)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			_, err := f.service.ChangeSeats(ctx, f.owner, f.team, quantity, fmt.Sprintf("race-%d-%s", quantity, f.x), &shown)
			outcomes <- err
		}()
	}
	close(start)
	bought := 0
	for range 2 {
		if err := <-outcomes; err == nil {
			bought++
		} else if !errors.Is(err, billing.ErrSeatsChanged) && !errors.Is(err, billing.ErrCheckoutPending) {
			t.Errorf("loser: %v", err)
		}
	}
	w, err := f.service.Overview(ctx, f.owner, f.team)
	if err != nil || bought != 1 || f.fake.updates["sub_"+f.team] != 1 || w.Quantity < 3 || w.ScheduledQuantity != nil {
		t.Fatalf("bought %d, updates %v, workspace %+v, err %v", bought, f.fake.updates, w, err)
	}
}

// Stripe's webhook about the released plan arrives while the plan is put back: it is scheduled once and stays.
func TestWebhookDuringTheRestoreSchedulesOnce(t *testing.T) {
	f, ctx := newSeatTeam(t, 3), context.Background()
	sub := "sub_" + f.team
	if _, err := f.service.ChangeSeats(ctx, f.owner, f.team, 2, "reduce"+f.x, nil); err != nil {
		t.Fatal(err)
	}
	before := len(f.fake.reductions)
	f.fake.decline[sub] = true
	calls, webhook := 0, make(chan error, 1)
	f.fake.probe = func() error {
		// Price, declined purchase, then the restore: the webhook starts inside it and gets time to run ahead.
		if calls++; calls == 3 {
			go func() {
				var event billing.StripeWebhook
				event.ID, event.Type = "evt_restore_"+f.x, "customer.subscription.updated"
				event.Data.Object.ID, event.Data.Object.Object = sub, "subscription"
				_, err := f.service.HandleWebhook(ctx, event)
				webhook <- err
			}()
			time.Sleep(300 * time.Millisecond)
		}
		return nil
	}
	if _, err := f.service.ChangeSeats(ctx, f.owner, f.team, 4, "declined"+f.x, nil); err == nil || errors.Is(err, billing.ErrSeatReductionGone) {
		t.Fatalf("declined: %v", err)
	}
	if err := <-webhook; err != nil {
		t.Fatal(err)
	}
	w, err := f.service.Overview(ctx, f.owner, f.team)
	if err != nil || w.ScheduledQuantity == nil || *w.ScheduledQuantity != 2 || f.fake.subs[sub].ScheduleID == "" || len(f.fake.reductions) != before+1 {
		t.Fatalf("workspace=%+v scheduled %d times, err=%v", w, len(f.fake.reductions)-before, err)
	}
}
