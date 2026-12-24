// Package ee is the paid part of the server: company sign-in and directory sync, plans and payments, audit log
// streaming, and the WorkOS and Stripe clients behind them. It plugs into the core through app.Edition; the core
// builds and runs without this folder. Its licence is server/ee/LICENSE.
package ee

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/auditstream"
	"github.com/pinksaucepasta/paperboat/server/ee/bandwidthgate"
	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/ee/legalconsent"
	"github.com/pinksaucepasta/paperboat/server/ee/routes"
	"github.com/pinksaucepasta/paperboat/server/ee/settings"
	"github.com/pinksaucepasta/paperboat/server/ee/teamidentity"
	"github.com/pinksaucepasta/paperboat/server/ee/workos"
	"github.com/pinksaucepasta/paperboat/server/internal/accountdeletion"
	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/breakglass"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// Edition is the hosted service.
func Edition() app.Edition {
	return app.Edition{
		Settings:   func() config.Extension { return settings.New() },
		CheckServe: checkServe,
		Parts:      parts,
	}
}

func checkServe(cfg config.Config) error {
	s := settings.Of(cfg).Secrets
	if strings.TrimSpace(s.WorkOSClientID) == "" || strings.TrimSpace(s.WorkOSAPIKey) == "" {
		return errors.New("PAPERBOAT_WORKOS_CLIENT_ID and PAPERBOAT_WORKOS_API_KEY are required to serve")
	}
	return nil
}

func parts(core app.Core) (app.Parts, error) {
	cfg, own, store := core.Config, settings.Of(core.Config), core.Store
	mailEnabled := cfg.Mail.Enabled()

	stripeClient := newStripeClient(cfg)
	workspaceBilling := billing.NewWorkspaceService(store, stripeClient, cfg.Secrets.EncryptionKey, billing.PortalConfigurations{Personal: own.Billing.PersonalPortalConfigurationID, Team: own.Billing.TeamPortalConfigurationID})
	if err := workspaceBilling.ConfigureTopupMaxQuantity(cfg.Billing.TopupMaxQuantity); err != nil {
		return app.Parts{}, err
	}
	policyContext, cancelPolicy := context.WithTimeout(context.Background(), cfg.HTTP.RequestTimeout)
	defer cancelPolicy()
	if err := workspaceBilling.InitializeAllowancePolicy(policyContext, cfg.Billing.PersonalAllowanceBytes); err != nil {
		return app.Parts{}, err
	}
	workspaceBilling.ConfigureNotificationMail(cfg.Mail, mailEnabled)
	workspaceBilling.SetThrottleRates(cfg.Billing.FairUse)
	priceReader, _ := stripeClient.(billing.PriceReader)

	auditStreams := auditstream.New(store, activity.New(store, cfg.Business), cfg.Business, cfg.Secrets.EncryptionKey, cfg.Mail, mailEnabled)

	// Team SSO and directory sync (PLAN F19); without a WorkOS API key the status still reads.
	var workOSOrganizations teamidentity.WorkOS
	if own.Secrets.WorkOSAPIKey != "" {
		workOSOrganizations = teamidentity.HTTPWorkOS{BaseURL: own.Providers.WorkOS.BaseURL, APIKey: own.Secrets.WorkOSAPIKey}
	}
	teamIdentity := teamidentity.New(store, workOSOrganizations, cfg.Business, cfg.Mail.InvitationLifetimeSeconds, strings.TrimRight(cfg.HTTP.BrowserLoginOrigin, "/")+"/team", workspaceBilling)

	operatorBilling := billing.NewOperatorService(store, priceReader, cfg)
	services := routes.Services{
		Billing:             workspaceBilling,
		BillingRecovery:     billing.NewWorkspaceRecoveryService(store, core.Audit, workspaceBilling),
		OperatorBilling:     operatorBilling,
		TeamIdentity:        teamIdentity,
		AuditStreams:        auditStreams,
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
		Every: cfg.Business.AuditStreamBatchWindow, Timeout: 2 * time.Minute, Run: auditStreams.Deliver}}
	if stripeClient != nil {
		workers = append(workers, app.Worker{Name: "worker_team_billing", Job: "team_billing_reconcile", Code: "team_billing_failed", Outcome: true,
			Every: time.Minute, Timeout: cfg.HTTP.RequestTimeout, Run: func(ctx context.Context) error { return workspaceBilling.ReconcileMemberships(ctx, 128) }})
	}
	if workOSOrganizations != nil {
		workers = append(workers, app.Worker{Name: "worker_team_identity", Job: "team_identity_sync", Code: "team_identity_sync_failed",
			Every: own.Business.WorkOSEventPoll, Timeout: 2 * time.Minute, Run: teamIdentity.Sync})
	}

	signIn := newSignIn(cfg)
	out := app.Parts{
		SignIn:       signIn,
		SignInClient: signIn.HTTPClient,
		Billing:      workspaceBilling,
		PlanSpeeds: controlplane.PlanSpeeds{Workspace: bandwidthgate.New(store), RelayPool: bandwidthgate.NewRelayPool(store),
			Paid: func(ctx context.Context, accounts []string) (map[string]bool, error) {
				return bandwidthgate.PaidAccounts(ctx, store, accounts)
			}},
		Sells:           operatorBilling.Sells(),
		PurchaseConsent: &httpapi.PurchaseConsent{Version: legalconsent.Version, Text: legalconsent.Text},
		Routes:          func(mux *http.ServeMux, opts httpapi.Options) { routes.Register(mux, opts, services) },
		Ready:           func() error { return ready(own) },
		Providers: map[string]bool{
			"workos": own.Secrets.WorkOSClientID != "" && own.Secrets.WorkOSAPIKey != "",
			"stripe": own.Secrets.StripeAPIKey != "",
		},
		Features:    []string{serverfeature.Billing, serverfeature.AuditStreams, serverfeature.ServerNodes, serverfeature.StatusPage, serverfeature.Releases},
		Credentials: credentials(cfg),
		Workers:     workers,
	}
	if workOSOrganizations != nil {
		out.Features = append(out.Features, serverfeature.TeamSSO, serverfeature.TeamSCIM)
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
