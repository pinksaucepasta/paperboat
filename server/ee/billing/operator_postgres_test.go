package billing_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

// catalogueStripe is Stripe's side of the catalogue: prices by lookup key, and the same price again for a repeated creation.
type catalogueStripe struct {
	mu      sync.Mutex
	live    bool
	refuses error
	byKey   map[string]billing.StripePrice // lookup key
	made    map[string]billing.StripePrice // idempotency key
	portals map[string][]string            // configuration: the price ids it offers
	prefix  string
}

func newCatalogueStripe(prefix string) *catalogueStripe {
	return &catalogueStripe{byKey: map[string]billing.StripePrice{}, made: map[string]billing.StripePrice{}, portals: map[string][]string{}, prefix: prefix}
}

func (f *catalogueStripe) Live() bool { return f.live }

func (f *catalogueStripe) PricesByLookupKey(_ context.Context, keys []string) (map[string]billing.StripePrice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]billing.StripePrice{}
	for _, key := range keys {
		if p, ok := f.byKey[key]; ok {
			out[key] = p
		}
	}
	return out, nil
}

func (f *catalogueStripe) CreatePrice(_ context.Context, in billing.NewStripePrice, key string) (billing.StripePrice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuses != nil {
		return billing.StripePrice{}, f.refuses
	}
	if p, ok := f.made[key]; ok {
		return p, nil
	}
	p := billing.StripePrice{ID: fmt.Sprintf("price_%s_%d", f.prefix, len(f.made)), ProductID: in.ProductID, Currency: "usd", Interval: in.Interval, UnitAmount: in.Cents, Active: true}
	f.made[key], f.byKey[in.LookupKey] = p, p
	return p, nil
}

func (f *catalogueStripe) OfferInPortal(_ context.Context, configuration string, prices map[string][]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.portals[configuration] = nil
	for _, ids := range prices {
		f.portals[configuration] = append(f.portals[configuration], ids...)
	}
	return nil
}

// emptyCatalogue clears what a new server does not have yet, before and after the test, and gives this process its plans back.
func emptyCatalogue(t *testing.T, store *db.DB) {
	t.Helper()
	clear := func() {
		if _, err := store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.billing_products WHERE provider='stripe'; DELETE FROM paperboat.billing_plan_limits`); err != nil {
			t.Error(err)
		}
	}
	clear()
	t.Cleanup(clear)
	for _, plan := range []limits.Plan{limits.Free, limits.Pro, limits.Team} {
		limits.SetForTest(t, plan, func(*limits.Limits) {})
	}
}

// catalogue is code: price id, for the active prices.
func catalogue(t *testing.T, store *db.DB) map[string]string {
	t.Helper()
	rows, err := store.SQL().QueryContext(t.Context(), `SELECT code,provider_price_id FROM paperboat.billing_products WHERE provider='stripe' AND active`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var code, price string
		if err := rows.Scan(&code, &price); err != nil {
			t.Fatal(err)
		}
		out[code] = price
	}
	return out
}

func operators(t *testing.T, store *db.DB) (admin, billingUser string) {
	t.Helper()
	x := fmt.Sprint(time.Now().UnixNano())
	admin, billingUser = "operator_admin_"+x, "operator_billing_"+x
	for id, role := range map[string]string{admin: "admin", billingUser: "billing"} {
		if _, err := store.SQL().ExecContext(t.Context(), `INSERT INTO paperboat.operator_accounts(id,email,password_hash,role,status) VALUES($1,$1||'@example.test','unused test login',$2,'active')`, id, role); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.billing_operator_operations WHERE actor_user_id IN ($1,$2)`, admin, billingUser)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM paperboat.operator_accounts WHERE id IN ($1,$2)`, admin, billingUser)
	})
	return admin, billingUser
}

var testPortals = billing.PortalConfigurations{Personal: "bpc_personal", Team: "bpc_team"}

func TestNewServerFillsItsCataloguePostgres(t *testing.T) {
	store := testStore(t)
	emptyCatalogue(t, store)
	ctx := t.Context()
	business := config.Default().Business
	stripe := newCatalogueStripe(fmt.Sprint(time.Now().UnixNano()))
	// One price is in Stripe already, as after a lost database: it is found, not made again.
	stripe.byKey["paperboat-pro-month"] = billing.StripePrice{ID: "price_found_" + stripe.prefix, ProductID: "paperboat_pro", Currency: "usd", Interval: "month", UnitAmount: 900, Active: true}

	// An add-on found at another amount than the settings name is made anew.
	stripe.byKey["paperboat-addon-saml-month"] = billing.StripePrice{ID: "price_old_" + stripe.prefix, ProductID: "paperboat_addon_saml", Currency: "usd", Interval: "month", UnitAmount: 1, Active: true}

	// Two servers start at once.
	var wait sync.WaitGroup
	for range 2 {
		wait.Go(func() {
			if err := billing.NewCatalogueService(store, stripe, business, testPortals).Ensure(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wait.Wait()
	first := catalogue(t, store)
	want := []string{"pro-month", "pro-year", "team-month", "team-year", "topup"}
	for _, addon := range billing.Addons {
		want = append(want, billing.AddonProductCode(addon, "month"), billing.AddonProductCode(addon, "year"))
	}
	for _, code := range want {
		if first[code] == "" {
			t.Errorf("the catalogue has no %s", code)
		}
	}
	if len(first) != len(want) || first["pro-month"] != "price_found_"+stripe.prefix || first["addon-saml-month"] == "price_old_"+stripe.prefix || len(stripe.made) != len(want)-1 {
		t.Fatalf("catalogue %v, %d prices made; want %d products and only the missing prices made", first, len(stripe.made), len(want))
	}
	if !slices.Contains(stripe.portals["bpc_personal"], first["pro-year"]) || !slices.Contains(stripe.portals["bpc_team"], first["team-year"]) || len(stripe.portals["bpc_personal"]) != 2 {
		t.Fatalf("the billing page offers %v", stripe.portals)
	}

	// A second start changes nothing, in Stripe or here.
	stripe.portals = map[string][]string{}
	service := billing.NewCatalogueService(store, stripe, business, testPortals)
	if err := service.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if again := catalogue(t, store); fmt.Sprint(again) != fmt.Sprint(first) || len(stripe.made) != len(want)-1 || len(stripe.portals) != 0 {
		t.Fatalf("a second start changed the catalogue: %v, %d made, billing page %v", again, len(stripe.made), stripe.portals)
	}

	// The live key gets its own prices, at what the plans cost now, and the test ones are gone from sale.
	live := newCatalogueStripe("live" + stripe.prefix)
	live.live = true
	if err := billing.NewCatalogueService(store, live, business, testPortals).Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	switched := catalogue(t, store)
	if len(switched) != len(want) || live.byKey["paperboat-pro-month"].UnitAmount != 900 || switched["pro-month"] != live.byKey["paperboat-pro-month"].ID {
		t.Fatalf("live catalogue %v, Pro a month %+v", switched, live.byKey["paperboat-pro-month"])
	}
}

func TestCatalogueSaysWhichStripePermissionIsMissingPostgres(t *testing.T) {
	store := testStore(t)
	emptyCatalogue(t, store)
	stripe := newCatalogueStripe(fmt.Sprint(time.Now().UnixNano()))
	stripe.refuses = &billing.StripePermissionError{Permission: "Prices: Write"}
	err := billing.NewCatalogueService(store, stripe, config.Default().Business, testPortals).Ensure(t.Context())
	if err == nil || !strings.Contains(err.Error(), "Prices: Write") {
		t.Fatalf("err=%v, want the missing permission", err)
	}
}

func TestAdminChangesAPlanPostgres(t *testing.T) {
	store := testStore(t)
	emptyCatalogue(t, store)
	ctx := t.Context()
	x := fmt.Sprint(time.Now().UnixNano())
	admin, billingUser := operators(t, store)
	stripe := newCatalogueStripe(x)
	fill := billing.NewCatalogueService(store, stripe, config.Default().Business, testPortals)
	if err := billing.StartPlans(ctx, store); err != nil {
		t.Fatal(err)
	}
	service := billing.NewOperatorService(store, fill)
	plans := func() map[limits.Plan]billing.PlanSettings {
		t.Helper()
		all, err := service.ListPlans(ctx, billingUser)
		if err != nil || len(all) != 3 || all[0].Plan != limits.Free || all[1].Plan != limits.Pro || all[2].Plan != limits.Team {
			t.Fatalf("plans=%+v err=%v", all, err)
		}
		return map[limits.Plan]billing.PlanSettings{limits.Free: all[0], limits.Pro: all[1], limits.Team: all[2]}
	}
	input := func(p billing.PlanSettings) billing.PlanInput {
		return billing.PlanInput{Limits: p.Limits, PriceMonth: p.PriceMonth, PriceYear: p.PriceYear, Revision: p.Revision}
	}
	cents := func(n int64) *int64 { return &n }

	// Before Stripe has the prices, the limits can change and a price cannot.
	pro := plans()[limits.Pro]
	if pro.PriceMonth != nil || pro.Limits != limits.Default(limits.Pro).PlanSet {
		t.Fatalf("a new server's Pro = %+v", pro)
	}
	early := input(pro)
	early.PriceMonth = cents(1000)
	if _, err := service.PutPlan(ctx, admin, "early-"+x, limits.Pro, "", early); !errors.Is(err, billing.ErrPlanUnpriced) {
		t.Fatalf("a price before Stripe has one: %v", err)
	}
	if err := fill.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	pro = plans()[limits.Pro]
	if pro.PriceMonth == nil || *pro.PriceMonth != 800 || pro.PriceYear == nil || *pro.PriceYear != 8000 {
		t.Fatalf("Pro's prices = %v, %v", pro.PriceMonth, pro.PriceYear)
	}

	change := input(pro)
	change.Limits.Machines, change.Limits.RelayMbit, change.PriceMonth = 2000, 200, cents(1000)
	if _, err := service.PutPlan(ctx, billingUser, "role-"+x, limits.Pro, "", change); !errors.Is(err, billing.ErrOperatorBillingForbidden) {
		t.Fatalf("the billing role changed a plan: %v", err)
	}
	below := input(pro)
	below.Limits.Machines = limits.Default(limits.Free).Machines - 1
	if _, err := service.PutPlan(ctx, admin, "below-"+x, limits.Pro, "", below); !errors.Is(err, billing.ErrPlanBelowFree) {
		t.Fatalf("Pro below Free: %v", err)
	}
	for name, bad := range map[string]func(*billing.PlanInput){
		"no machines": func(in *billing.PlanInput) { in.Limits.Machines = 0 },
		"cheap":       func(in *billing.PlanInput) { in.PriceMonth = cents(99) },
	} {
		in := input(pro)
		bad(&in)
		if _, err := service.PutPlan(ctx, admin, name+x, limits.Pro, "", in); !errors.Is(err, billing.ErrOperatorBillingInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	free := input(plans()[limits.Free])
	free.PriceMonth = cents(500)
	if _, err := service.PutPlan(ctx, admin, "free-"+x, limits.Free, "", free); !errors.Is(err, billing.ErrOperatorBillingInvalid) {
		t.Fatalf("a price for Free: %v", err)
	}

	made := len(stripe.made)
	changed, err := service.PutPlan(ctx, admin, "change-"+x, limits.Pro, "more machines", change)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Limits.Machines != 2000 || *changed.PriceMonth != 1000 || *changed.PriceYear != 8000 || changed.Revision != pro.Revision+1 || len(stripe.made) != made+1 {
		t.Fatalf("changed=%+v, %d prices made", changed, len(stripe.made)-made)
	}
	if got := limits.ForPlan(limits.Pro); got.Machines != 2000 || got.RelayMbit != 200 {
		t.Fatalf("this server still enforces %+v", got.PlanSet)
	}
	if replayed, err := service.PutPlan(ctx, admin, "change-"+x, limits.Pro, "more machines", change); err != nil || replayed.Revision != changed.Revision || len(stripe.made) != made+1 {
		t.Fatalf("replay=%+v err=%v, %d prices made", replayed, err, len(stripe.made)-made)
	}
	if _, err := service.PutPlan(ctx, admin, "stale-"+x, limits.Pro, "", change); !errors.Is(err, billing.ErrOperatorBillingConflict) {
		t.Fatalf("a change of an older version: %v", err)
	}

	// New customers get the new price; the old one stays for who pays it, off sale. A new start keeps it.
	if err := fill.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	now := catalogue(t, store)
	if now["pro-month"] != "" || now["pro-month-2"] != stripe.byKey["paperboat-pro-month"].ID || !slices.Contains(stripe.portals["bpc_personal"], now["pro-month-2"]) || len(stripe.portals["bpc_personal"]) != 2 {
		t.Fatalf("on sale %v, billing page %v", now, stripe.portals)
	}
	// Once with a key of the other mode and back: the changed price is on sale again, not the first one.
	live := newCatalogueStripe("live" + x)
	live.live = true
	for _, mode := range []*catalogueStripe{live, stripe} {
		if err := billing.NewCatalogueService(store, mode, config.Default().Business, testPortals).Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		if on := catalogue(t, store); on["pro-month"] != "" || on["pro-month-2"] != mode.byKey["paperboat-pro-month"].ID || mode.byKey["paperboat-pro-month"].UnitAmount != 1000 {
			t.Fatalf("live=%v: on sale %v, want Pro at $10 (%+v)", mode.live, on, mode.byKey["paperboat-pro-month"])
		}
	}
	if got := plans()[limits.Pro]; *got.PriceMonth != 1000 || got.Limits.Machines != 2000 {
		t.Fatalf("after a new start Pro is %+v", got)
	}

	// Another server, and one that starts later, read what is stored.
	limits.Apply(map[limits.Plan]limits.PlanSet{limits.Pro: limits.Default(limits.Pro).PlanSet})
	if err := billing.StartPlans(ctx, store); err != nil || limits.ForPlan(limits.Pro).Machines != 2000 {
		t.Fatalf("after a start: %d machines, err=%v", limits.ForPlan(limits.Pro).Machines, err)
	}

	// The audit log has the old and the new value.
	var raw []byte
	if err := store.SQL().QueryRowContext(ctx, `SELECT changes FROM paperboat.audit_events WHERE actor_user_id=$1 AND event_type='plan_settings.changed'`, admin).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if text := string(raw); !strings.Contains(text, `"machines"`) || !strings.Contains(text, "1000") || !strings.Contains(text, "2000") || !strings.Contains(text, `"price_month"`) || strings.Contains(text, `"price_year"`) || !json.Valid(raw) {
		t.Fatalf("audit event: %s", text)
	}
}

// PlanAbove counts who is over the new limits.
func TestPlanAboveCountsTheCustomersOverALimitPostgres(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	_, billingUser := operators(t, store)
	x := fmt.Sprint(time.Now().UnixNano())
	user := "usr_above_" + x
	insertUser(t, store, user, user+"@example.test")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspace_usage_periods WHERE workspace_id='personal:'||$1`, user)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE id='personal:'||$1`, user)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.user_machines WHERE user_id=$1`, user)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, user)
	})
	service := billing.NewOperatorService(store, nil)
	above := func(plan limits.Plan, set limits.PlanSet) map[planlimits.Kind]int64 {
		t.Helper()
		got, err := service.PlanAbove(ctx, billingUser, plan, set)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	set := limits.Default(limits.Free).PlanSet
	set.TrafficBytes, set.Machines = 100, 1
	before := above(limits.Free, set)
	pro := above(limits.Pro, set)
	for i := range 2 {
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$1,$3,'linux','amd64','/workspace','offline','occupied')`, fmt.Sprintf("um_above_%d_%s", i, x), user, fmt.Sprintf("above-%d", i))
	}
	exec(`INSERT INTO paperboat.billing_workspaces(id,user_id) VALUES('personal:'||$1,$1)`, user)
	exec(`INSERT INTO paperboat.billing_workspace_usage_periods(workspace_id,period_start,period_end,included_bytes,consumed_bytes,observed_bytes,paid,budget_start) VALUES('personal:'||$1,now()-interval '1 hour',now()+interval '1 day',1000,101,101,false,now()-interval '1 hour')`, user)
	after := above(limits.Free, set)
	if after[planlimits.Machines] != before[planlimits.Machines]+1 || after[planlimits.Traffic] != before[planlimits.Traffic]+1 || after[planlimits.Publications] != before[planlimits.Publications] {
		t.Fatalf("above went from %v to %v; want one more over machines and traffic", before, after)
	}
	if got := above(limits.Pro, set); fmt.Sprint(got) != fmt.Sprint(pro) {
		t.Fatalf("a Free customer counts for Pro: %v, before %v", got, pro)
	}
	set.TrafficBytes, set.Machines = 101, 2
	if got := above(limits.Free, set); got[planlimits.Machines] > before[planlimits.Machines] || got[planlimits.Traffic] > before[planlimits.Traffic] {
		t.Fatalf("exactly at the limit counts as above: %v", got)
	}
}
