package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

var plans = []limits.Plan{limits.Free, limits.Pro, limits.Team}

// A price for a month or a year, in US cents: at least one dollar, at most ten thousand.
const minPlanCents, maxPlanCents = 100, 1_000_000

// ErrPlanBelowFree refuses a Pro that includes less than Free of anything.
var ErrPlanBelowFree = fmt.Errorf("the Pro plan must include at least as much as Free: %w", operatoractions.ErrInvalid)

// ErrPlanUnpriced means the plan's first price is not in Stripe yet.
var ErrPlanUnpriced = errors.New("the plan has no price in Stripe yet")

// PlanSettings is one plan as an admin sees and changes it.
type PlanSettings struct {
	Plan   limits.Plan    `json:"plan"`
	Limits limits.PlanSet `json:"limits"`
	// The prices for new customers, in US cents: null on Free, and before Stripe has them.
	PriceMonth *int64 `json:"price_month"`
	PriceYear  *int64 `json:"price_year"`
	Revision   int64  `json:"revision"`
}

// PlanInput is the whole plan as it should be. A price that differs from the one on sale is a new one: who already pays keeps theirs.
type PlanInput struct {
	Limits     limits.PlanSet `json:"limits"`
	PriceMonth *int64         `json:"price_month"`
	PriceYear  *int64         `json:"price_year"`
	Revision   int64          `json:"revision"`
}

// StartPlans stores what each plan includes when the server has nothing stored yet.
func StartPlans(ctx context.Context, store *db.DB) error {
	// The row also holds the grace after a failed renewal.
	if _, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.billing_operator_policy(singleton) VALUES(true) ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	for _, plan := range plans {
		set, err := json.Marshal(limits.Default(plan).PlanSet)
		if err != nil {
			return err
		}
		if _, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.billing_plan_limits(plan,limits) VALUES($1,$2) ON CONFLICT DO NOTHING`, string(plan), string(set)); err != nil {
			return err
		}
	}
	return LoadPlans(ctx, store)
}

// LoadPlans makes the stored plans the ones this process enforces. Every server runs it again and again, so a change made on one
// server reaches all.
func LoadPlans(ctx context.Context, store *db.DB) error {
	rows, err := store.Pool().Query(ctx, `SELECT plan,limits,revision FROM paperboat.billing_plan_limits`)
	if err != nil {
		return err
	}
	stored, err := pgx.CollectRows(rows, scanPlan)
	if err != nil {
		return err
	}
	sets := map[limits.Plan]limits.PlanSet{}
	for _, p := range stored {
		if !p.Limits.Valid() {
			return fmt.Errorf("the stored limits of the plan %s are not valid", p.Plan)
		}
		sets[p.Plan] = p.Limits
	}
	limits.Apply(sets)
	return nil
}

// scanPlan reads plan, limits and revision. A limit the row does not name yet has its starting value.
func scanPlan(row pgx.CollectableRow) (p PlanSettings, err error) {
	var stored []byte
	if err = row.Scan(&p.Plan, &stored, &p.Revision); err != nil {
		return p, err
	}
	p.Limits = limits.Default(p.Plan).PlanSet
	return p, json.Unmarshal(stored, &p.Limits)
}

// plansTx reads the plans with their prices on sale, locked for a change.
func (s *OperatorService) plansTx(ctx context.Context, tx *db.Tx, lock string) ([]PlanSettings, error) {
	rows, err := tx.Query(ctx, `SELECT plan,limits,revision FROM billing_plan_limits ORDER BY array_position(ARRAY['free','pro','team'],plan) `+lock)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scanPlan)
	if err != nil {
		return nil, err
	}
	stored, err := soldPrices(ctx, tx)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].PriceMonth, out[i].PriceYear = s.priceOnSale(stored, out[i].Plan, "month"), s.priceOnSale(stored, out[i].Plan, "year")
	}
	return out, nil
}

func (s *OperatorService) priceOnSale(stored []sold, plan limits.Plan, interval string) *int64 {
	o, ok := offerOf(plan, interval)
	for _, v := range stored {
		if ok && v.active && o.sells(v) && (s.catalogue == nil || v.live == s.catalogue.stripe.Live()) {
			return &v.cents
		}
	}
	return nil
}

func (s *OperatorService) ListPlans(ctx context.Context, actorID string) (out []PlanSettings, err error) {
	err = s.store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := requireBillingRole(ctx, tx, actorID, false); err != nil {
			return err
		}
		out, err = s.plansTx(ctx, tx, "")
		return err
	})
	return out, err
}

// PlanAbove counts the customers of the plan that use more now than set allows.
func (s *OperatorService) PlanAbove(ctx context.Context, actorID string, plan limits.Plan, set limits.PlanSet) (out map[planlimits.Kind]int64, err error) {
	err = s.store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := requireBillingRole(ctx, tx, actorID, false); err != nil {
			return err
		}
		out, err = planlimits.Above(ctx, tx, planlimits.Plan(plan), set)
		return err
	})
	return out, err
}

// newPrice is a price to make: from is the one on sale.
type newPrice struct {
	offer offer
	from  int64
	cents int64
	price StripePrice
}

// PutPlan changes what a plan includes and what it costs new customers.
func (s *OperatorService) PutPlan(ctx context.Context, actorID, key string, plan limits.Plan, reason string, in PlanInput) (PlanSettings, error) {
	var out PlanSettings
	if strings.TrimSpace(key) == "" || len(reason) > audit.MaxText || in.Revision < 1 || !in.Limits.Valid() {
		return out, ErrOperatorBillingInvalid
	}
	hash, err := operatorHash(struct {
		Plan   limits.Plan
		Reason string
		Input  PlanInput
	}{plan, reason, in})
	if err != nil {
		return out, err
	}
	var before PlanSettings
	var changes []newPrice
	replayed := false
	// check runs twice: before anything is made in Stripe, and again with what Stripe made, when it stores it.
	check := func(ctx context.Context, tx *db.Tx) error {
		if err := requireBillingRole(ctx, tx, actorID, true); err != nil {
			return err
		}
		if replayed, err = operationReplayTx(ctx, tx, key, hash, &out); replayed || err != nil {
			return err
		}
		all, err := s.plansTx(ctx, tx, "FOR UPDATE")
		if err != nil {
			return err
		}
		sets := map[limits.Plan]limits.PlanSet{}
		before = PlanSettings{}
		for _, p := range all {
			sets[p.Plan] = p.Limits
			if p.Plan == plan {
				before = p
			}
		}
		if before.Plan == "" {
			return ErrOperatorBillingNotFound
		}
		if before.Revision != in.Revision {
			return ErrOperatorBillingConflict
		}
		sets[plan] = in.Limits
		if !sets[limits.Pro].AtLeast(sets[limits.Free]) {
			return ErrPlanBelowFree
		}
		return nil
	}
	if err := s.store.InTx(ctx, check); err != nil || replayed {
		return out, err
	}
	for _, v := range []struct {
		interval string
		from, to *int64
	}{{"month", before.PriceMonth, in.PriceMonth}, {"year", before.PriceYear, in.PriceYear}} {
		if v.to == nil || v.from != nil && *v.from == *v.to {
			continue
		}
		o, sellable := offerOf(plan, v.interval)
		if !sellable || *v.to < minPlanCents || *v.to > maxPlanCents {
			return out, ErrOperatorBillingInvalid
		}
		if v.from == nil || s.catalogue == nil {
			return out, ErrPlanUnpriced
		}
		price, err := s.catalogue.stripe.CreatePrice(ctx, o.newPrice(*v.to), "plan-price:"+key+":"+v.interval)
		if err != nil {
			return out, fmt.Errorf("make the new price in Stripe: %w", err)
		}
		changes = append(changes, newPrice{offer: o, from: *v.from, cents: *v.to, price: price})
	}
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := check(ctx, tx); err != nil || replayed {
			return err
		}
		for _, c := range changes {
			if err := sellInstead(ctx, tx, c, s.catalogue.stripe.Live()); err != nil {
				return err
			}
		}
		set, err := json.Marshal(in.Limits)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE billing_plan_limits SET limits=$2,revision=revision+1,updated_at=now() WHERE plan=$1`, string(plan), string(set)); err != nil {
			return err
		}
		out = PlanSettings{Plan: plan, Limits: in.Limits, PriceMonth: before.PriceMonth, PriceYear: before.PriceYear, Revision: before.Revision + 1}
		for _, c := range changes {
			if c.offer.Interval == "month" {
				out.PriceMonth = &c.cents
			} else {
				out.PriceYear = &c.cents
			}
		}
		return recordOperatorResult(ctx, tx, s.audit, key, "put_plan", hash, out, audit.Event{ActorUserID: actorID, EventType: "plan_settings.changed", ResourceType: "plan_settings", ResourceID: string(plan),
			TargetName: strings.ToUpper(string(plan[:1])) + string(plan[1:]), Changes: planChanges(before, out)})
	})
	if err != nil || replayed {
		return out, err
	}
	limits.Apply(map[limits.Plan]limits.PlanSet{plan: out.Limits})
	return out, nil
}

// sellInstead puts the new price on sale and takes the offer's others off; the catalogue worker then tells Stripe's billing page.
// Subscriptions keep the price they were sold at.
func sellInstead(ctx context.Context, tx *db.Tx, c newPrice, live bool) error {
	stored, err := soldPrices(ctx, tx)
	if err != nil {
		return err
	}
	number, old := 1, []string{}
	for _, v := range stored {
		if c.offer.sells(v) {
			number++
			old = append(old, v.code)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE billing_products SET active=false,version=version+1,updated_at=now() WHERE code=ANY($1) AND active`, old); err != nil {
		return err
	}
	added, err := insertPrice(ctx, tx, c.offer, fmt.Sprintf("%s-%d", c.offer.Code, number), c.price, live)
	if err == nil && !added {
		return ErrOperatorBillingConflict
	}
	return err
}

func planChanges(before, after PlanSettings) []audit.Change {
	b, a := before.Limits, after.Limits
	return audit.Changed(
		audit.Change{Field: "traffic_included", Before: b.TrafficBytes, After: a.TrafficBytes},
		audit.Change{Field: "machines", Before: b.Machines, After: a.Machines},
		audit.Change{Field: "tunnels", Before: b.Publications, After: a.Publications},
		audit.Change{Field: "tcp_udp_tunnels", Before: b.RawTunnels, After: a.RawTunnels},
		audit.Change{Field: "browser_terminals", Before: b.BrowserTerminals, After: a.BrowserTerminals},
		audit.Change{Field: "viewers_per_shared_terminal", Before: b.ViewersPerSharedTerminal, After: a.ViewersPerSharedTerminal},
		audit.Change{Field: "relay_mbit", Before: b.RelayMbit, After: a.RelayMbit},
		audit.Change{Field: "slow_mbit", Before: b.SlowMbit, After: a.SlowMbit},
		audit.Change{Field: "price_month", Before: before.PriceMonth, After: after.PriceMonth},
		audit.Change{Field: "price_year", Before: before.PriceYear, After: after.PriceYear},
	)
}

// offerOf is the plan's offer for the interval; Free has none.
func offerOf(plan limits.Plan, interval string) (offer, bool) {
	for _, o := range offers(config.Business{}) {
		if o.Code == string(plan)+"-"+interval {
			return o, true
		}
	}
	return offer{}, false
}
