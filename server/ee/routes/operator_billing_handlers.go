package routes

import (
	"net/http"
	"strconv"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/ee/operatorbilling"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
)

// registerOperatorBilling serves the plans and the billing policy to operators.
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
	mux.Handle("PUT /v1/admin/billing/products/{code}", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input billing.ProductInput
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		p, _ := principalFromContext(r.Context())
		result, err := service.PutProduct(r.Context(), p.User.ID, r.Header.Get("Idempotency-Key"), r.PathValue("code"), r.Header.Get("Operator-Reason"), input)
		if httpapi.OperatorMutationError(w, r, err) {
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: result})
	})))
	mux.Handle("GET /v1/admin/config/billing", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFromContext(r.Context())
		result, err := service.Policy(r.Context(), p.User.ID)
		if httpapi.OperatorMutationError(w, r, err) {
			return
		}
		writeJSON(w, 200, SuccessResponse{Data: result})
	})))
	mux.Handle("PUT /v1/admin/config/billing", operatorRoute(opts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input billing.OperatorPolicy
		if !decodeStrictJSON(w, r, &input) {
			return
		}
		p, _ := principalFromContext(r.Context())
		result, err := service.PutPolicy(r.Context(), p.User.ID, r.Header.Get("Idempotency-Key"), r.Header.Get("Operator-Reason"), input)
		if httpapi.OperatorMutationError(w, r, err) {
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
