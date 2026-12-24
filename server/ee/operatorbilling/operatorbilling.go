// Package operatorbilling is the operator's side of plans: what they give a workspace without payment (a plan for some
// days, extra bandwidth or a higher limit), the page that shows it, and the payment actions waiting at Stripe. It adds
// its kinds to the core's operator actions and reads.
package operatorbilling

import (
	"context"
	"reflect"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// Register adds the gift actions and the reads; a nil service is left out.
func Register(actions *operatoractions.Service, reads *operator.Service) {
	if reads != nil {
		reads.Add("entitlements", nil, false, func(ctx context.Context, tx *db.Tx, target, _ string, _ int) (any, error) {
			return readEntitlements(ctx, tx, target)
		})
		reads.Add("billing_operations", []auth.Role{auth.RoleBilling}, true, func(ctx context.Context, tx *db.Tx, target, after string, limit int) (any, error) {
			return readBillingOperations(ctx, tx, target, after, limit)
		})
	}
	if actions == nil {
		return
	}
	add := func(kind, event string, fits func(operatoractions.Input) bool, run func(context.Context, *db.Tx, string, string, string, string, operatoractions.Input, *operatoractions.Result) error, metadata func(operatoractions.Input, operatoractions.Result) map[string]any) {
		actions.Add(kind, operatoractions.Action{Event: event, Resource: "billing_workspace", Fits: fits, Metadata: metadata,
			Run: func(ctx context.Context, tx *db.Tx, actor, target, reason string, in operatoractions.Input, out *operatoractions.Result) error {
				return run(ctx, tx, actor, kind, target, reason, in, out)
			}})
	}
	plan := func(ctx context.Context, tx *db.Tx, _, kind, target, _ string, in operatoractions.Input, out *operatoractions.Result) error {
		return grantAction(ctx, tx, kind, target, in, out)
	}
	add("plan_grant", "plan.granted", func(in operatoractions.Input) bool {
		rest := in
		rest.Revision, rest.ProductCode, rest.Days, rest.Quantity = 0, "", 0, 0
		return bare(rest) && in.Revision >= 1 && in.ProductCode != "" && in.Days >= 1 && in.Days <= maxGrantDays && in.Quantity >= 0 && in.Quantity <= teams.MaximumMembers()
	}, plan, func(in operatoractions.Input, out operatoractions.Result) map[string]any {
		return map[string]any{"product_code": in.ProductCode, "days": in.Days, "quantity": in.Quantity, "expires_at": out.ExpiresAt}
	})
	add("plan_revoke", "plan.grant_ended", func(in operatoractions.Input) bool {
		rest := in
		rest.Revision = 0
		return bare(rest) && in.Revision >= 1
	}, plan, nil)
	add("entitlement_grant", "allowance.granted", func(in operatoractions.Input) bool {
		rest := in
		rest.Entitlement, rest.Amount, rest.EndsAt = "", 0, ""
		return bare(rest) && in.Entitlement != ""
	}, entitlementAction, func(in operatoractions.Input, out operatoractions.Result) map[string]any {
		return map[string]any{"entitlement": in.Entitlement, "amount": in.Amount, "ends_at": in.EndsAt, "grant_id": out.GrantID}
	})
	add("entitlement_revoke", "allowance.ended", func(in operatoractions.Input) bool {
		rest := in
		rest.GrantID = ""
		return bare(rest) && in.GrantID != ""
	}, entitlementAction, func(_ operatoractions.Input, out operatoractions.Result) map[string]any {
		return map[string]any{"grant_id": out.GrantID}
	})
}

// bare reports that rest, an input without a kind's own fields, carries nothing else. An empty block_ips list counts as none.
func bare(rest operatoractions.Input) bool {
	if len(rest.BlockIPs) == 0 {
		rest.BlockIPs = nil
	}
	return reflect.DeepEqual(rest, operatoractions.Input{})
}
