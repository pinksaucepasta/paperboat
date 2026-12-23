package routes

import (
	"net/http"
	"strconv"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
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
