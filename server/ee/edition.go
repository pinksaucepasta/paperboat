// Package ee is the paid part of the server: company sign-in and directory sync, plans and payments, audit log
// streaming, several server machines for one installation, and the WorkOS and Stripe clients behind them. It plugs into the core through app.Edition; the core
// builds and runs without this folder. Its licence is server/ee/LICENSE.
package ee

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/miekg/dns"
	"github.com/pinksaucepasta/paperboat/server/ee/auditstream"
	"github.com/pinksaucepasta/paperboat/server/ee/bandwidthgate"
	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/ee/legalconsent"
	"github.com/pinksaucepasta/paperboat/server/ee/routes"
	"github.com/pinksaucepasta/paperboat/server/ee/servernodes"
	"github.com/pinksaucepasta/paperboat/server/ee/settings"
	"github.com/pinksaucepasta/paperboat/server/ee/teamidentity"
	"github.com/pinksaucepasta/paperboat/server/ee/workos"
	"github.com/pinksaucepasta/paperboat/server/internal/accountdeletion"
	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/breakglass"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/publicdial"
	"github.com/pinksaucepasta/paperboat/server/internal/workspacedomain"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// Edition is the hosted service.
func Edition() app.Edition {
	return app.Edition{
		Settings:   func() config.Extension { return settings.New() },
		CheckServe: checkServe,
		Parts:      parts,
		Commands:   []app.Command{{Name: "enroll-node", Usage: "enroll-node -region R -instance slot-NN -host H -config-out PATH", Run: servernodes.Command}},
	}
}

func checkServe(cfg config.Config) error {
	s := settings.Of(cfg).Secrets
	if strings.TrimSpace(s.WorkOSClientID) == "" || strings.TrimSpace(s.WorkOSAPIKey) == "" {
		return errors.New("PAPERBOAT_WORKOS_CLIENT_ID and PAPERBOAT_WORKOS_API_KEY are required to serve")
	}
	if cfg.Environment == config.EnvironmentProduction && !cfg.Billing.Limits.NoPlans && strings.TrimSpace(cfg.Mail.PrivacyURL) == "" {
		return errors.New("PAPERBOAT_PRIVACY_URL is required in production")
	}
	return nil
}

func parts(core app.Core) (app.Parts, error) {
	cfg, own, store := core.Config, settings.Of(core.Config), core.Store

	stripeClient := newStripeClient(cfg)
	portals := billing.PortalConfigurations{Personal: own.Billing.PersonalPortalConfigurationID, Team: own.Billing.TeamPortalConfigurationID}
	workspaceBilling := billing.NewWorkspaceService(store, stripeClient, cfg.Secrets.EncryptionKey, portals)
	if err := workspaceBilling.ConfigureTopupMaxQuantity(cfg.Billing.TopupMaxQuantity); err != nil {
		return app.Parts{}, err
	}
	policyContext, cancelPolicy := context.WithTimeout(context.Background(), cfg.HTTP.RequestTimeout)
	defer cancelPolicy()
	if err := billing.StartPlans(policyContext, store); err != nil {
		return app.Parts{}, err
	}
	workspaceBilling.ConfigureNotificationMail(cfg.Mail)
	var catalogue *billing.CatalogueService
	if provider, ok := stripeClient.(billing.CatalogueProvider); ok {
		catalogue = billing.NewCatalogueService(store, provider, cfg.Business, portals)
	}

	auditStreams := auditstream.New(store, activity.New(store, cfg.Business), cfg.Business, cfg.Secrets.EncryptionKey, cfg.Mail)

	// How a team's people come from its company (PLAN F19); without a WorkOS API key there is no SAML.
	var workOSOrganizations teamidentity.WorkOS
	if own.Secrets.WorkOSAPIKey != "" {
		workOSOrganizations = teamidentity.HTTPWorkOS{BaseURL: own.Providers.WorkOS.BaseURL, APIKey: own.Secrets.WorkOSAPIKey}
	}
	teamIdentity := teamidentity.New(store, workOSOrganizations, cfg.Business, cfg.Mail.InvitationLifetimeSeconds, strings.TrimRight(cfg.HTTP.BrowserLoginOrigin, "/")+"/team", workspaceBilling)

	teamIdentity.ConfigureCompany(teamidentity.Company{
		OIDC:          &oidclogin.Client{HTTP: oidclogin.HTTPClient(publicdial.Client(10 * time.Second).Transport), Key: cfg.Secrets.EncryptionKey},
		EncryptionKey: cfg.Secrets.EncryptionKey, ConsoleOrigin: cfg.HTTP.BrowserLoginOrigin, AgentLifetime: cfg.MCP.MaxAuthorizationAge,
		Google: own.Providers.Google.BaseURL, Microsoft: own.Providers.Microsoft.BaseURL,
		TXT: func(ctx context.Context, name string) ([]string, error) {
			return workspacedomain.OwnServersDNS(ctx, name, dns.TypeTXT)
		},
	})

	teamIdentity.ConfigureSCIM(cfg.HTTP.PublicBaseURL)
	teamIdentity.ConfigureNotices(cfg.Mail)
	teamIdentity.ConfigureGoogle(teamidentity.Google{GoogleDirectory: own.Providers.GoogleDirectory, HTTP: publicdial.Client(30 * time.Second)})

	services := routes.Services{
		Billing:             workspaceBilling,
		BillingRecovery:     billing.NewWorkspaceRecoveryService(store, core.Audit, workspaceBilling),
		OperatorBilling:     billing.NewOperatorService(store, catalogue),
		TeamIdentity:        teamIdentity,
		AuditStreams:        auditStreams,
		ServerNodes:         servernodes.NewEnroller(store, cfg),
		StripeWebhookSecret: own.Secrets.StripeWebhookSecret,
		WorkOSActionsSecret: own.Secrets.WorkOSActionsSecret,
	}
	if cfg.Secrets.TestFixturesToken != "" {
		fixtures, err := newTestFixtures(cfg, store, core.Audit)
		if err != nil {
			return app.Parts{}, err
		}
		services.TestFixtures = fixtures
	}
	workers := []app.Worker{{Name: "worker_audit_streams", Job: "audit_stream_delivery", Code: "audit_stream_delivery_failed",
		Every: cfg.Business.AuditStreamBatchWindow, Timeout: 2 * time.Minute, Run: auditStreams.Deliver},
		// A plan changed on one server counts on all of them within this time.
		{Name: "worker_plans", Job: "plans_load", Code: "plans_load_failed", EveryServer: true,
			Every: 20 * time.Second, Timeout: cfg.HTTP.RequestTimeout, Run: func(ctx context.Context) error { return billing.LoadPlans(ctx, store) }},
		// Tunnels pause when a personal workspace's Pro ends, and run again when it is paid.
		{Name: "worker_tunnel_limits", Job: "tunnel_limits", Code: "tunnel_limits_failed",
			Every: 15 * time.Second, Timeout: 2 * time.Minute, Run: workspaceBilling.FitTunnels}}
	if catalogue != nil {
		workers = append(workers, app.Worker{Name: "worker_catalogue", Job: "catalogue_ensure", Code: "catalogue_ensure_failed",
			Every: time.Minute, Timeout: 2 * time.Minute, Run: catalogue.Ensure})
	}
	if stripeClient != nil {
		catchUp := catchUpPayments(store, workspaceBilling)
		workers = append(workers, app.Worker{Name: "worker_team_billing", Job: "team_billing_reconcile", Code: "team_billing_failed", Outcome: true,
			Every: time.Minute, Timeout: catchUpTimeout + cfg.HTTP.RequestTimeout, Run: func(ctx context.Context) error {
				missed := catchUp(ctx)
				ctx, cancel := context.WithTimeout(ctx, cfg.HTTP.RequestTimeout)
				defer cancel()
				return errors.Join(missed, workspaceBilling.ReconcileExpiredRenewals(ctx, 128), workspaceBilling.ReconcileMemberships(ctx, 128))
			}})
	}
	workers = append(workers, app.Worker{Name: "worker_team_identity", Job: "team_identity_sync", Code: "team_identity_sync_failed",
		Every: own.Business.WorkOSEventPoll, Timeout: 2 * time.Minute, Run: teamIdentity.Sync},
		app.Worker{Name: "worker_google_directory", Job: "google_directory_read", Code: "google_directory_read_failed",
			Every: 10 * time.Second, Timeout: 4 * time.Minute, Run: teamIdentity.ReadGoogle})

	regional := servernodes.Regional{Domain: own.RegionalDomain, HTTPSAddress: own.RegionalHTTPSAddress}
	names, err := servernodes.NewRegionalDNS(store, cfg, regional)
	if err != nil {
		return app.Parts{}, err
	}
	if names != nil {
		// One certificate issuance can take minutes; each publication is bounded inside.
		workers = append(workers, app.Worker{Name: "worker_server_names", Job: "edge_dns_publication", Code: "edge_dns_reconcile_failed",
			Every: 10 * time.Second, Timeout: 15 * time.Minute, Run: names.Sync})
	}

	signIn := newSignIn(cfg)
	out := app.Parts{
		SignIn:       signIn,
		SignInClient: signIn.HTTPClient,
		Billing:      workspaceBilling,
		PlanSpeeds: controlplane.PlanSpeeds{Workspace: bandwidthgate.New(store), RelayPool: bandwidthgate.NewRelayPool(store),
			Plans: func(ctx context.Context, accounts []string) (map[string][]limits.Plan, error) {
				return bandwidthgate.Plans(ctx, store, accounts)
			}},
		PurchaseConsent: &httpapi.PurchaseConsent{Version: legalconsent.Version, Text: legalconsent.Text},
		Routes:          func(mux *http.ServeMux, opts httpapi.Options) { routes.Register(mux, opts, services) },
		Ready:           func() error { return ready(own) },
		Providers: map[string]bool{
			"workos": own.Secrets.WorkOSClientID != "" && own.Secrets.WorkOSAPIKey != "",
			"stripe": own.Secrets.StripeAPIKey != "",
		},
		Credentials: credentials(cfg),
		Workers:     workers,
		Serve:       servernodes.Serve(cfg, store, regional),
	}
	if regional.Domain != "" {
		// Servers in other regions read their local database copy: a client's own writes are waited for.
		out.Middleware = func(next http.Handler) http.Handler { return servernodes.CommitPosition(store, next) }
	}
	out.Features = []string{serverfeature.AuditStreams, serverfeature.ServerNodes, serverfeature.TeamSCIM}
	for _, optional := range []struct {
		on    bool
		names []string
	}{
		{catalogue != nil, []string{serverfeature.Billing}},
		{workOSOrganizations != nil, []string{serverfeature.TeamSSO}},
		{cfg.Secrets.StatusNodesToken != "", []string{serverfeature.StatusPage}},
		{cfg.ReleaseDirectory != "", []string{serverfeature.Releases}},
	} {
		if optional.on {
			out.Features = append(out.Features, optional.names...)
		}
	}
	// A nil Stripe client leaves subscription jobs failing until Stripe is configured.
	out.Subscriptions, _ = stripeClient.(accountdeletion.Subscriptions)
	return out, nil
}

// credentials are the hosted service's own entries of the emergency rotation checklist, only those configured.
func credentials(cfg config.Config) []breakglass.Provider {
	own := settings.Of(cfg).Secrets
	var list []breakglass.Provider
	if own.WorkOSAPIKey != "" {
		list = append(list, breakglass.Provider{Name: "WorkOS", What: "API key, client id and actions secret", Where: "WorkOS dashboard, API keys and webhooks", Link: "https://dashboard.workos.com"})
	}
	if own.StripeAPIKey != "" {
		list = append(list, breakglass.Provider{Name: "Stripe", What: "API key and webhook signing secret", Where: "Stripe dashboard, Developers, API keys and Webhooks", Link: "https://dashboard.stripe.com/apikeys"})
	}
	// Only the server that serves release files publishes them.
	if cfg.ReleaseDirectory != "" {
		list = append(list, breakglass.Provider{Name: "Release SSH key", What: "write access to the release host", Where: "GitHub environment paperboat-tuf-published secrets and the release host's authorized_keys"})
	}
	return list
}

const catchUpTimeout, catchUpRetry = 5 * time.Minute, 5 * time.Minute

// catchUpPayments takes in, after a maintenance, the payment messages Stripe could not deliver meanwhile.
// A failed try is repeated after catchUpRetry: each one lists all of them again.
func catchUpPayments(store *db.DB, service *billing.WorkspaceService) func(context.Context) error {
	var retryAt time.Time
	return func(ctx context.Context) error {
		if time.Now().Before(retryAt) {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, catchUpTimeout)
		defer cancel()
		err := maintenance.CatchUpPayments(ctx, store, service.FetchUndelivered)
		if err != nil {
			retryAt = time.Now().Add(catchUpRetry)
		}
		return err
	}
}

func ready(s *settings.Settings) error {
	if s.Secrets.WorkOSClientID == "" || s.Secrets.WorkOSAPIKey == "" || s.Providers.WorkOS.BaseURL == "" {
		return errors.New("WorkOS is not configured")
	}
	return nil
}

func newSignIn(cfg config.Config) workos.HTTPWorkOSVerifier {
	s := settings.Of(cfg)
	return workos.HTTPWorkOSVerifier{
		BaseURL:    s.Providers.WorkOS.BaseURL,
		ClientID:   s.Secrets.WorkOSClientID,
		APIKey:     s.Secrets.WorkOSAPIKey,
		HTTPClient: app.ProviderHTTPClient("workos", cfg.HTTP.RequestTimeout),
	}
}

// newStripeClient is nil without a key. Only production may charge real cards: anywhere else a live key is refused.
func newStripeClient(cfg config.Config) billing.StripeClient {
	s := settings.Of(cfg)
	if s.Secrets.StripeAPIKey == "" {
		return nil
	}
	return billing.HTTPStripeClient{BaseURL: s.Providers.Stripe.BaseURL, APIKey: s.Secrets.StripeAPIKey,
		AutomaticTax: s.Business.StripeTax, AllowLive: cfg.Environment == config.EnvironmentProduction}
}
