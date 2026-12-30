package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/accountdeletion"
	"github.com/pinksaucepasta/paperboat/server/internal/accountingauthority"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/breakglass"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
)

// Edition is what a build adds to the core server. The zero value is the core alone, where everything is included
// (config.WithoutPlans, planlimits.Everything, claimEdition); server/ee fills it for the hosted service. The core never imports server/ee: its main package passes the edition in.
type Edition struct {
	// Settings returns the edition's own settings at their defaults, to load with the configuration.
	Settings func() config.Extension
	// Commands are the edition's own paperboat-server commands.
	Commands []Command
	// CheckServe refuses a configuration the edition cannot serve with.
	CheckServe func(config.Config) error
	// Parts builds the edition's services on the open database.
	Parts func(Core) (Parts, error)
}

// Command is one command line of paperboat-server: Run gets the arguments after Name.
type Command struct {
	Name, Usage string
	Run         func(args []string, stdout, stderr io.Writer) error
}

// Running is the server an edition's Serve runs beside.
type Running struct {
	Handler     http.Handler
	Logger      *slog.Logger
	Maintenance *maintenance.State
	StartedAt   time.Time
}

// Core is what the edition's services are built on.
type Core struct {
	Config config.Config
	Store  *db.DB
	Audit  *audit.Writer
}

// SignIn is a sign-in provider: it verifies a sign-in, deletes a closed account's user, and ends the authorization a
// person gave a hosted MCP client.
type SignIn interface {
	auth.SignInVerifier
	accountdeletion.Users
	mcpauth.Revoker
}

// Billing is what the core asks about a workspace's plan: a seat for a machine, and its traffic allowance.
type Billing interface {
	usermachines.SeatAuthorizer
	accountingauthority.QuotaChecker
	controlplane.ScopedBandwidthDebiter
}

// Parts are the services an edition plugs into the core. A nil one is absent.
type Parts struct {
	SignIn SignIn
	// SignInClient reads the provider's published keys (hosted MCP tokens).
	SignInClient *http.Client
	Billing      Billing
	// PlanSpeeds slows traffic past a plan's included amount.
	PlanSpeeds controlplane.PlanSpeeds
	// PurchaseConsent is what a buyer agrees to before paying, published in the client configuration.
	PurchaseConsent *httpapi.PurchaseConsent
	// Subscriptions cancels the paid subscriptions of a deleted or banned account.
	Subscriptions accountdeletion.Subscriptions
	// Routes registers the edition's HTTP routes with the core's.
	Routes func(*http.ServeMux, httpapi.Options)
	// Ready refuses readiness while the edition is not configured.
	Ready func() error
	// Providers are the edition's entries of the operator status page: configured or not.
	Providers map[string]bool
	// Features are what the edition adds (shared/serverfeature); clients read them in the client configuration.
	Features []string
	// Credentials are the third-party credentials an emergency key rotation must name.
	Credentials []breakglass.Provider
	Workers     []Worker
	// Middleware wraps the routes inside the core's own request handling.
	Middleware func(http.Handler) http.Handler
	// Serve runs while the server does, in every server process, until ctx ends. stop shuts the server down
	// gracefully, as SIGTERM does.
	Serve func(ctx context.Context, running Running, stop func())
}

// check refuses an edition that would start and slow nobody, or give paying customers the Free speed, without a word.
func (p Parts) check() error {
	for name, missing := range map[string]bool{
		"Workspace": p.PlanSpeeds.Workspace == nil, "RelayPool": p.PlanSpeeds.RelayPool == nil, "Plans": p.PlanSpeeds.Plans == nil,
	} {
		if missing {
			return fmt.Errorf("this build's edition is incomplete: PlanSpeeds.%s is not set", name)
		}
	}
	return nil
}

// Worker is a periodic job of the edition. A failure is recorded under Job and Code; the job runs again next time.
type Worker struct {
	Name, Job, Code string
	Every, Timeout  time.Duration
	Run             func(context.Context) error
	// EveryServer runs it in every server process, not only in the one that leads.
	EveryServer bool
	// Outcome also records each run's outcome as an operation named Name.
	Outcome bool
}

// claimEdition writes which edition runs on this database, where the SQL that asks for a plan reads it
// (team_paid_entitled, workspace_navigation_gated). A core server refuses a database the full server has used: started there by
// mistake, it would give every customer everything.
func claimEdition(ctx context.Context, store *db.DB, full bool) error {
	if full {
		_, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.installation_edition AS e(edition) VALUES('full')
 ON CONFLICT (singleton) DO UPDATE SET edition='full' WHERE e.edition<>'full'`)
		if err != nil {
			return fmt.Errorf("record the server edition: %w", err)
		}
		return nil
	}
	var edition string
	if err := store.Pool().QueryRow(ctx, `INSERT INTO paperboat.installation_edition AS e(edition) VALUES('core')
 ON CONFLICT (singleton) DO UPDATE SET edition=e.edition RETURNING edition`).Scan(&edition); err != nil {
		return fmt.Errorf("record the server edition: %w", err)
	}
	if edition != "core" {
		return errors.New("this database belongs to the full Paperboat server, and this build is the core without server/ee: start the full server, or give the core its own database")
	}
	return nil
}

// connected are the optional things the operator of this server connected in its settings file. What an admin connects in
// the panel is added at each answer (httpapi.Options.features).
func connected(cfg config.Config) []string {
	features := []string{}
	for name, on := range map[string]bool{
		serverfeature.GitHub:       cfg.GitHub.AppID != "",
		serverfeature.GitHubToken:  cfg.GitHubTokens(),
		serverfeature.ErrorTracker: cfg.Reporting.APIBaseURL != "" && cfg.Secrets.SentryAPIToken != "",
		serverfeature.Analytics:    cfg.Analytics.PostHogProjectID != "" && cfg.Secrets.PostHogPersonalKey != "",
		// Only a server without plans: the hosted service keeps a team's files in the team's own bucket alone.
		serverfeature.PersonalBucket: cfg.Billing.Limits.NoPlans,
		serverfeature.ServerStorage:  cfg.Billing.Limits.NoPlans && cfg.Diagnostics.ObjectEndpoint != "",
	} {
		if on {
			features = append(features, name)
		}
	}
	slices.Sort(features)
	return features
}

func (w Worker) worker(reports *supportreport.Service) workers.Worker {
	return periodicTunnelWorker(w.Every, func(ctx context.Context) error {
		run, cancel := context.WithTimeout(ctx, w.Timeout)
		defer cancel()
		err := w.Run(run)
		workers.IterationFailure(ctx, w.Job, w.Code, err)
		if w.Outcome {
			outcome := "success"
			if err != nil {
				outcome = "failed"
			}
			if errors.Is(ctx.Err(), context.Canceled) {
				outcome = "canceled"
			}
			reports.Operation(ctx, w.Name, outcome, "", -1)
		}
		return ctx.Err()
	})
}
