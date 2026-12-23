package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// maintenanceWork is the background work that does not simply stop while maintenance is on. A worker that is not named
// stops: every kind of work added later does, until somebody decides otherwise here.
var maintenanceWork = map[string]maintenance.Work{
	// What the servers need to come back, and the emergency key change.
	"worker_maintenance":           maintenance.Runs,
	"worker_mint_withdrawals":      maintenance.Runs,
	"worker_machine_events":        maintenance.Runs,
	"worker_peer_policy":           maintenance.Runs,
	"worker_edge_dns":              maintenance.Runs,
	"worker_platform_certificates": maintenance.Runs,
	"worker_breakglass":            maintenance.Runs,
	"worker_node_capacity":         maintenance.Runs,
	"worker_operational_health":    maintenance.Runs,
	// What marks things as gone because they were not heard from.
	"worker_machines":          maintenance.Settles,
	"worker_recipe_machines":   maintenance.Settles,
	"worker_preview_leases":    maintenance.Settles,
	"worker_tunnel_expiry":     maintenance.Settles,
	"worker_stale_nodes":       maintenance.Settles,
	"worker_edge_sets":         maintenance.Settles,
	"worker_managed_ingress":   maintenance.Settles,
	"worker_selfhost_ingress":  maintenance.Settles,
	"worker_team_entitlements": maintenance.Settles, // a renewal paid meanwhile is fetched first (catchUpPayments)
}

func maintenanceGate(mode *maintenance.State, progress *workers.Progress) func(string, workers.Worker) workers.Worker {
	return func(name string, worker workers.Worker) workers.Worker {
		return mode.Hold(maintenanceWork[name], worker, func(held bool) { progress.Hold(name, held) })
	}
}

// catchUpPayments takes in, after a maintenance, the payment messages Stripe could not deliver meanwhile.
// A failed try is repeated after catchUpRetry: each one lists all of them again.
func catchUpPayments(store *db.DB, service *billing.WorkspaceService) func(context.Context) error {
	var retryAt time.Time
	return func(ctx context.Context) error {
		if time.Now().Before(retryAt) {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		err := maintenance.CatchUpPayments(ctx, store, service.FetchUndelivered)
		if err != nil {
			retryAt = time.Now().Add(catchUpRetry)
		}
		return err
	}
}

const catchUpRetry = 5 * time.Minute

// startRetry is how often a server that cannot start tries again while its machine is in maintenance.
const startRetry = 15 * time.Second

// StartInMaintenance starts the server. When it does not start and its machine was put into maintenance by hand, a small
// server that needs no database takes its place and says so to everybody, until the real one starts (as Immich's
// maintenance program does). Without that file the failure is returned at once.
func StartInMaintenance(ctx context.Context, cfg config.Config, logger *slog.Logger, start func() (*App, error)) (*App, error) {
	server, failure := start()
	if failure == nil {
		return server, nil
	}
	inMaintenance := func() bool {
		file, err := maintenance.ReadFile(cfg.StateDirectory)
		return file != nil || err != nil
	}
	if !inMaintenance() {
		return nil, failure
	}
	logger.Error("the server does not start; its machine is in maintenance, so it only says so until it does", "error", failure)
	small := newHTTPServer(cfg.HTTP, maintenanceOnly(cfg))
	stopped := make(chan error, 1)
	go func() { defer safego.Report(); stopped <- small.ListenAndServe() }()
	defer small.Close()
	ticker := time.NewTicker(startRetry)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err := <-stopped:
			return nil, errors.Join(failure, err)
		case <-ticker.C:
		}
		if server, failure = start(); failure == nil {
			return server, nil
		}
		if !inMaintenance() {
			return nil, failure
		}
	}
}

func maintenanceOnly(cfg config.Config) http.Handler {
	mux := http.NewServeMux()
	healthy := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	mux.HandleFunc("GET /healthz", healthy)
	mux.HandleFunc("GET /readyz", healthy)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		file, err := maintenance.ReadFile(cfg.StateDirectory)
		if file == nil || err != nil {
			file = &maintenance.File{}
		}
		httpapi.RefuseForMaintenance(file.Notice, cfg.HTTP.AllowedOrigins).ServeHTTP(w, r)
	})
	return mux
}
