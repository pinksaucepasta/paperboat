package servernodes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// Regional is where each region's servers are named: https://<region>.<Domain>. An empty Domain names none.
type Regional struct {
	Domain, DNSZoneID, HTTPSAddress string
}

// Serve is what a server does for the list of servers while it runs (not a leader job): it heartbeats its own row, so
// the shared record lists all equal servers, and serves its region's name. stop ends the server gracefully when an
// operator drains it. A server without a region (one server) does neither.
func Serve(cfg config.Config, store *db.DB, regional Regional) func(context.Context, app.Running, func()) {
	return func(ctx context.Context, running app.Running, stop func()) {
		r := cfg.Reporting
		if r.Region == "" {
			return
		}
		node := Node{ID: r.Region + "-" + r.Instance, Region: r.Region, Version: buildinfo.Version, Commit: buildinfo.Commit, StartedAt: running.StartedAt,
			Maintenance: running.Maintenance.Mark, MaintenanceChanged: running.Maintenance.Changed}
		if regional.Domain != "" {
			https := &RegionalTLS{DB: store, Node: node, Domain: regional.Domain, Key: cfg.Secrets.EncryptionKey,
				Address: cmp.Or(regional.HTTPSAddress, ":443"), Handler: running.Handler, Logger: running.Logger, ShutdownTimeout: cfg.HTTP.ShutdownTimeout}
			go func() {
				defer safego.Report()
				if err := https.Run(ctx); err != nil && ctx.Err() == nil {
					running.Logger.Error("server node cannot serve its regional name; check that its HTTPS port is free", "name", https.Name(), "error", err)
				}
			}()
		}
		Run(ctx, store, node, reportHeartbeat(ctx, running.Logger), func() {
			running.Logger.Info("server node draining: shutting down gracefully")
			stop()
		})
	}
}

// reportHeartbeat handles each server node heartbeat. A node whose heartbeat keeps failing looks stale or dead to the
// orchestrator: one tracker report per streak of failures, which the next recorded beat ends. A removed node is an
// operator's action, not a failure.
func reportHeartbeat(ctx context.Context, logger *slog.Logger) func(error) {
	var streak reporting.Streaks
	return func(err error) {
		switch {
		case err == nil:
			supportreport.EndStreak(ctx, &streak, "", "service_lifecycle")
		case errors.Is(err, ErrRemoved):
			logger.Warn("server node removed by an operator; heartbeat stopped")
		default:
			supportreport.CaptureStreak(ctx, &streak, "", "service_lifecycle", "service_error", "server_nodes_unavailable", fmt.Errorf("server node heartbeat: %w", err))
			logger.Warn("server node heartbeat failed", "error", err)
		}
	}
}
