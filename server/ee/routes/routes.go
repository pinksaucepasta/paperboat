// Package routes serves the HTTP API of server/ee: plans and payments, company sign-in and directory sync, audit log
// streaming, several server machines and the WorkOS and Stripe webhooks. It registers beside the core's routes (httpapi.Options.Extend) and
// answers with the core's own helpers.
package routes

import (
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/auditstream"
	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/ee/servernodes"
	"github.com/pinksaucepasta/paperboat/server/ee/teamidentity"
	"github.com/pinksaucepasta/paperboat/server/ee/testfixtures"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
)

var (
	writeError           = httpapi.WriteError
	writeErrorDetails    = httpapi.WriteErrorDetails
	writeJSON            = httpapi.WriteJSON
	noStore              = httpapi.NoStore
	decodeStrictJSON     = httpapi.DecodeStrictJSON
	limitEnvironmentJSON = httpapi.LimitJSON
	readInventoryQuery   = httpapi.ReadInventoryQuery
	principalFromContext = httpapi.PrincipalFromContext
	vaultScopePrincipal  = httpapi.AccountFromRequest
	requireAuth          = httpapi.RequireAuth
	requireAnyAuth       = httpapi.RequireAnyAuth
	requireScope         = httpapi.RequireScope
	requireCSRF          = httpapi.RequireCSRF
	operatorRoute        = httpapi.OperatorRoute
	operatorMutation     = httpapi.OperatorMutation
	operatorRead         = httpapi.OperatorRead
	operatorPageLimit    = httpapi.OperatorPageLimit
)

// SuccessResponse is the core's success envelope.
type SuccessResponse = httpapi.SuccessResponse

// Services are what the routes serve.
type Services struct {
	Billing         *billing.WorkspaceService
	BillingRecovery *billing.WorkspaceRecoveryService
	OperatorBilling *billing.OperatorService
	TeamIdentity    *teamidentity.Service
	AuditStreams    *auditstream.Service
	// ServerNodes is the list of server machines of this installation.
	ServerNodes *servernodes.Enroller
	// TestFixtures is nil without a fixtures token; its routes are then absent.
	TestFixtures *testfixtures.Service
	// StripeWebhookSecret and WorkOSActionsSecret verify the providers' calls.
	StripeWebhookSecret string
	WorkOSActionsSecret string
}

// Register adds the routes to mux.
func Register(mux *http.ServeMux, opts httpapi.Options, s Services) {
	read := func(h http.Handler) http.Handler {
		return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:read", h))
	}
	write := func(h http.Handler) http.Handler {
		return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("machines:connect", requireCSRF(opts.Auth, h)))
	}
	registerAuditStreamRoutes(mux, s.AuditStreams, read, write)
	registerTeamIdentityRoutes(mux, s.TeamIdentity, read, write)
	registerCompanySignIn(mux, opts, s.TeamIdentity)
	registerSetupLink(mux, opts, s.TeamIdentity)
	registerSCIM(mux, opts, s.TeamIdentity)

	account := func(h http.Handler) http.Handler {
		return requireAnyAuth(opts.Auth, opts.DeviceAuth, requireScope("account:read", h))
	}
	browser := func(h http.Handler) http.Handler { return requireAuth(opts.Auth, requireCSRF(opts.Auth, h)) }
	origins := opts.Config.HTTP.AllowedOrigins
	mux.Handle("POST /v1/teams", write(paidTeamCreation(s.Billing, origins)))
	mux.Handle("GET /v1/billing/workspaces/personal", account(workspaceBillingOverview(s.Billing)))
	mux.Handle("GET /v1/billing/workspaces/personal/products", account(workspaceBillingProducts(s.Billing)))
	mux.Handle("POST /v1/billing/workspaces/personal/topups", browser(workspaceBillingMutation(s.Billing, origins, false)))
	mux.Handle("POST /v1/billing/workspaces/personal/checkout", browser(workspaceBillingMutation(s.Billing, origins, false)))
	mux.Handle("POST /v1/billing/workspaces/personal/portal", browser(workspaceBillingMutation(s.Billing, origins, true)))
	mux.Handle("GET /v1/billing/workspaces/teams/{team_id}/seats/preview", requireAuth(opts.Auth, workspaceSeatChange(s.Billing, true)))
	mux.Handle("PUT /v1/billing/workspaces/teams/{team_id}/addon", browser(workspaceAddonChange(s.Billing)))
	mux.Handle("POST /v1/billing/workspaces/teams/{team_id}/seats", browser(workspaceSeatChange(s.Billing, false)))
	mux.Handle("GET /v1/billing/workspaces/teams/{team_id}", account(workspaceBillingOverview(s.Billing)))
	mux.Handle("GET /v1/billing/workspaces/teams/{team_id}/products", account(workspaceBillingProducts(s.Billing)))
	mux.Handle("POST /v1/billing/workspaces/teams/{team_id}/topups", browser(workspaceBillingMutation(s.Billing, origins, false)))
	mux.Handle("POST /v1/billing/workspaces/teams/{team_id}/checkout", browser(workspaceBillingMutation(s.Billing, origins, false)))
	mux.Handle("POST /v1/billing/workspaces/teams/{team_id}/portal", browser(workspaceBillingMutation(s.Billing, origins, true)))
	mux.HandleFunc("POST /v1/webhooks/stripe", stripeWorkspaceWebhook(s.Billing, s.StripeWebhookSecret))
	// Registered even without the secret (503 until it is set) so WorkOS reaches a handler, never a 404.
	mux.HandleFunc("POST /v1/webhooks/workos/registration", workOSRegistrationAction(opts.Auth, s.WorkOSActionsSecret, time.Now))

	mux.Handle("POST /v1/admin/billing/workspace-operations/{operation_id}/retire", operatorRoute(opts, adminRetireWorkspaceBillingOperation(s.BillingRecovery)))
	mux.Handle("POST /v1/admin/billing/workspace-operations/{operation_id}/reconcile-checkout", operatorRoute(opts, adminReconcileWorkspaceCheckout(s.BillingRecovery)))
	mux.Handle("POST /v1/admin/billing/workspace-operations/{operation_id}/supersede-portal", operatorRoute(opts, adminSupersedeWorkspacePortal(s.BillingRecovery)))
	registerOperatorBilling(mux, opts, s.OperatorBilling)
	registerOperatorRecords(mux, opts)
	registerTestFixtureRoutes(mux, s.TestFixtures)
	registerServerNodes(mux, opts, s.ServerNodes)
}
