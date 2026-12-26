package routes

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/ee/operatorbilling"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

// registerOperatorBilling serves the catalogue and the plans to operators.
func registerOperatorBilling(mux *http.ServeMux, opts httpapi.Options, service *billing.OperatorService) {
	mux.Handle("GET /v1/admin/billing/products", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		limit := 50
		if raw := r.URL.Query().Get("limit"); raw != "" {
			var err error
			limit, err = strconv.Atoi(raw)
			if err != nil || limit < 1 || limit > 100 {
				writeError(w, r, 400, "invalid_request", "Limit must be between 1 and 100.")
				return
			}
		}
		result, err := service.ListProducts(r.Context(), p.User.ID, r.URL.Query().Get("after"), limit)
		if httpapi.OperatorMutationError(w, r, err) {
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: result})
	})))
	mux.Handle("GET /v1/admin/plans", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		result, err := service.ListPlans(r.Context(), p.User.ID)
		if planError(w, r, err) {
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: map[string]any{"plans": result}})
	})))
	mux.Handle("PUT /v1/admin/plans/{plan}", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input billing.PlanInput
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		p, _ := principalFromContext(r.Context())
		result, err := service.PutPlan(r.Context(), p.User.ID, r.Header.Get("Idempotency-Key"), limits.Plan(r.PathValue("plan")), r.Header.Get("Operator-Reason"), input)
		if planError(w, r, err) {
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: result})
	})))
	mux.Handle("GET /v1/admin/plans/{plan}/above", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var set limits.PlanSet
		q := r.URL.Query()
		traffic, err := strconv.ParseInt(q.Get("traffic_bytes"), 10, 64)
		set.TrafficBytes = traffic
		for name, into := range map[string]*int{"machines": &set.Machines, "publications": &set.Publications, "browser_terminals": &set.BrowserTerminals, "raw_tunnels": &set.RawTunnels} {
			if err == nil {
				*into, err = strconv.Atoi(q.Get(name))
			}
		}
		if err != nil || traffic < 0 || min(set.Machines, set.Publications, set.BrowserTerminals, set.RawTunnels) < 0 {
			writeError(w, r, 400, "invalid_request", "Every limit must be a number, 0 or more.")
			return
		}
		p, _ := principalFromContext(r.Context())
		result, err := service.PlanAbove(r.Context(), p.User.ID, limits.Plan(r.PathValue("plan")), set)
		if planError(w, r, err) {
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: result})
	})))
}

// registerOperatorRecords adds the plans and allowances operators give away, and the payment actions, to the core's
// operator actions and reads, and serves them.
func registerOperatorRecords(mux *http.ServeMux, opts httpapi.Options) {
	operatorbilling.Register(opts.OperatorActions, opts.Operator)
	if opts.OperatorAuth == nil {
		return
	}
	if opts.OperatorActions != nil {
		for _, route := range []struct{ pattern, kind string }{
			{"POST /v1/admin/billing/workspaces/{workspace_id}/grant", "plan_grant"},
			{"POST /v1/admin/billing/workspaces/{workspace_id}/revoke", "plan_revoke"},
			{"POST /v1/admin/billing/workspaces/{workspace_id}/entitlements", "entitlement_grant"},
			{"POST /v1/admin/billing/workspaces/{workspace_id}/entitlements/revoke", "entitlement_revoke"},
		} {
			mux.Handle(route.pattern, operatorRoute(opts, operatorMutation(opts.OperatorActions, route.kind, "workspace_id")))
		}
	}
	if opts.Operator != nil {
		mux.Handle("GET /v1/admin/billing/workspace-operations", operatorRoute(opts, operatorRead(opts.Operator, "billing_operations", "")))
		mux.Handle("GET /v1/admin/billing/workspaces/{workspace_id}/entitlements", operatorRoute(opts, operatorRead(opts.Operator, "entitlements", "workspace_id")))
	}
}

// planError answers what an admin can do something about; the rest is answered as every operator action is.
func planError(w http.ResponseWriter, r *http.Request, err error) bool {
	var permission *billing.StripePermissionError
	switch {
	case errors.As(err, &permission):
		writeError(w, r, 409, "stripe_permission_missing", "The Stripe API key doesn’t have the \""+permission.Permission+"\" permission. Enable it in the Stripe dashboard, then try again.")
	case errors.Is(err, billing.ErrPlanUnpriced):
		writeError(w, r, 409, "plan_unpriced", "Stripe has no price for this plan yet, so it cannot change.")
	case errors.Is(err, billing.ErrPlanBelowFree):
		writeError(w, r, 400, "plan_below_free", "Pro must include at least as much as Free.")
	default:
		return httpapi.OperatorMutationError(w, r, err)
	}
	return true
}
