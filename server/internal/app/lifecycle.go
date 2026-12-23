package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	pbgithub "github.com/pinksaucepasta/paperboat/server/internal/github"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/servernodes"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"github.com/pinksaucepasta/paperboat/shared/health"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
)

func normalizeHelperIssuer(raw string) string {
	return config.NormalizeIssuer(raw)
}

func mintKeyProvider(cfg config.Config) (*mint.Provider, error) {
	var provider *mint.Provider
	var err error
	if len(cfg.Secrets.MintSigningKeys) > 0 {
		provider, err = mint.ParseKeys(cfg.Secrets.MintSigningKeys, cfg.CLIAuth.MintActiveKeyID, cfg.CLIAuth.MintJWKSMaxAge)
	} else if cfg.Environment != config.EnvironmentProduction {
		provider, err = mint.NewEphemeral(cfg.CLIAuth.MintJWKSMaxAge)
	} else {
		return nil, errors.New("mint signing keys are not configured")
	}
	if err != nil {
		return nil, err
	}
	if err = provider.Withdraw(cfg.CLIAuth.MintWithdrawnKeyIDs); err != nil {
		return nil, err
	}
	if err = provider.ConfigureAdmissionLifetime(cfg.CLIAuth.MintProofLifetime); err != nil {
		return nil, err
	}
	return provider, nil
}

func githubClient(cfg config.Config) pbgithub.Client {
	return pbgithub.HTTPClient{
		BaseURL:  cfg.Providers.GitHub.BaseURL,
		TokenURL: cfg.GitHub.OAuthTokenURL,
		Client:   ProviderHTTPClient("github", cfg.HTTP.RequestTimeout),
	}
}

// ProviderHTTPClient calls a third-party provider and counts its requests under the provider's name.
func ProviderHTTPClient(provider string, timeout time.Duration) *http.Client {
	//paperboat:allow-source-policy default-http owner=server-runtime reason=instrument-standard-transport-behind-configured-timeout
	return &http.Client{Timeout: timeout, Transport: serverdiagnostics.InstrumentProviderTransport(provider, http.DefaultTransport)}
}

// helperHTTPClient carries the server's own requests to machines: runtime hosts are dialed at an edge
// that can serve them now (runtimeattachment.EdgeDialer), so an edge restart does not fail them.
func helperHTTPClient(store *db.DB, timeout time.Duration) *http.Client {
	client, _ := helperHTTPClientWithDialer(store, timeout)
	return client
}

// helperHTTPClientWithDialer also returns the dialer, whose Prune drops pooled connections to an edge
// that no longer serves a runtime host. Pooled connections are health-checked: a frozen edge (its
// process paused, its kernel still ACKing) is detected within a few seconds and the connection closed,
// instead of every later request to the machine queueing behind it.
func helperHTTPClientWithDialer(store *db.DB, timeout time.Duration) (*http.Client, runtimeattachment.EdgeDialer) {
	//paperboat:allow-source-policy default-http owner=server-runtime reason=instrument-standard-transport-behind-configured-timeout
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := runtimeattachment.EdgeDialer{DB: store, Dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, Wait: 5 * time.Second, Conns: &runtimeattachment.EdgeConns{}}
	transport.DialContext = dialer.DialContext
	runtimeattachment.ConfigureEdgeHealth(transport)
	return &http.Client{Timeout: timeout, Transport: serverdiagnostics.InstrumentProviderTransport("helper", transport)}, dialer
}

func publicURLSecure(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https"
}

func (a *App) Run(ctx context.Context) error {
	defer a.healthMonitor.Close()
	if ctx == nil {
		ctx = context.Background()
	}
	stopReporting := func() {}
	if a.supportReports != nil {
		reportGoroutinePanics(a.supportReports)
		reportingCtx, cancelReporting := context.WithCancel(context.Background())
		reportingDone := make(chan struct{})
		go func() { defer safego.Report(); defer close(reportingDone); _ = a.supportReports.Run(reportingCtx) }()
		stopReporting = func() { cancelReporting(); <-reportingDone }
		defer stopReporting()
	}
	runContext, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	telemetryEvents, telemetryErr := sharedtelemetry.NewEventLog(1024)
	if telemetryErr != nil {
		return fmt.Errorf("start telemetry event log: %w", telemetryErr)
	}
	telemetryEvents.SetObserver(a.supportReports.ObserveEvent)
	a.telemetryEvents = telemetryEvents
	a.telemetryHTTP.Events = telemetryEvents
	if a.telemetryDiagnostics != nil {
		a.telemetryDiagnostics.SetEventLog(telemetryEvents)
	}
	a.telemetryProducer.Events = telemetryEvents
	defer telemetryEvents.Close()
	a.telemetryStartedAt = time.Now().UTC()
	if a.telemetryMetrics != nil {
		_ = a.telemetryMetrics.IncCounter(telemetry.MetricServiceRestarts, sharedmetrics.Labels{"outcome": "success"})
	}
	a.updateServiceTelemetry(health.StatusReady, "running", "Control-plane service is running.", "", health.RetryNone, time.Time{})
	serverErrors := make(chan error, 1)
	workerErrors := make(chan error, 1)
	go func() { defer safego.Report(); a.runWarmUp(runContext) }()
	go func() {
		defer safego.Report()
		a.logger.Info("http server starting", "address", a.cfg.HTTP.Address)
		if err := a.server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrors <- err
			return
		}
		serverErrors <- nil
	}()
	// A rollout signals the retired server with SIGUSR1 once traffic moved: it stops its workers and
	// releases worker leadership to the new version, while it keeps serving its held connections.
	workerContext, drainWorkers := context.WithCancel(runContext)
	defer drainWorkers()
	drainSignal := make(chan os.Signal, 1)
	signal.Notify(drainSignal, syscall.SIGUSR1)
	defer signal.Stop(drainSignal)
	workersDrained := make(chan struct{})
	go func() {
		defer safego.Report()
		select {
		case <-drainSignal:
			a.logger.Info("server draining: stopping background workers")
			// Held event waits answer now, so hosts wait again through the proxy, which sends them to the
			// replacement; otherwise they stay on this server until their wait ends (2026-11-12, canary).
			// Before the workers stop, so anyone who sees them stopped also sees the waits drained.
			if a.machineEvents != nil {
				a.machineEvents.Drain()
			}
			drainWorkers()
		case <-workerContext.Done():
		}
	}()
	go func() { defer safego.Report(); a.db.RunReplicaLag(runContext) }()
	go a.maintenance.Watch(runContext)
	go func() {
		defer safego.Report()
		if a.updatePolicy == nil {
			return
		}
		if err := a.updatePolicy.RaiseToOldest(runContext); err != nil && runContext.Err() == nil {
			a.logger.Error("the oldest pb this release works with was not recorded; the next start tries again", "error", err)
		}
	}()
	listeners := cmp.Or(a.listeners, workers.NewSupervisor())
	go func() {
		defer safego.Report()
		// Each listener reports its own failures (observedWorker); Run ends with runContext.
		if err := listeners.Run(runContext); err != nil && runContext.Err() == nil {
			a.logger.Error("per-process listeners stopped", "error", err)
		}
	}()
	// An operator's drain (servernodes.Drain) shuts this node down the way SIGTERM does: not ready, event waits
	// answered, GOAWAY, held requests finish within the shutdown timeout.
	nodeDrained := make(chan struct{})
	if r := a.cfg.Reporting; r.Region != "" {
		// Every node heartbeats its own row (not a leader job), so the shared record lists all equal nodes.
		node := servernodes.Node{ID: r.Region + "-" + r.Instance, Region: r.Region, Version: buildinfo.Version, Commit: buildinfo.Commit, StartedAt: a.telemetryStartedAt,
			Maintenance: a.maintenance.Mark, MaintenanceChanged: a.maintenance.Changed}
		go func() {
			defer safego.Report()
			servernodes.Run(runContext, a.db, node, reportHeartbeat(runContext, a.logger),
				func() { a.logger.Info("server node draining: shutting down gracefully"); close(nodeDrained) })
		}()
		if a.cfg.RegionalDomain != "" {
			regional := &servernodes.RegionalTLS{DB: a.db, Node: node, Domain: a.cfg.RegionalDomain, Key: a.cfg.Secrets.EncryptionKey,
				Address: cmp.Or(a.cfg.RegionalHTTPSAddress, ":443"), Handler: a.server.Handler, Logger: a.logger, ShutdownTimeout: a.cfg.HTTP.ShutdownTimeout}
			go func() {
				defer safego.Report()
				if err := regional.Run(runContext); err != nil && runContext.Err() == nil {
					a.logger.Error("server node cannot serve its regional name; check that its HTTPS port is free", "name", regional.Name(), "error", err)
				}
			}()
		}
	}
	go func() {
		defer safego.Report()
		err := a.worker.Run(workerContext)
		if runContext.Err() == nil && workerContext.Err() != nil {
			setWorkerMode(a.telemetryMetrics, "drained")
			a.logger.Info("server drained: background workers stopped")
			close(workersDrained)
			return
		}
		workerErrors <- err
	}()

	var runErr error
	failureCode := "service_failure"
	var workerErr error
	workerDone := false
	select {
	case <-ctx.Done():
		runErr = ctx.Err()
	case <-nodeDrained:
	case err := <-serverErrors:
		failureCode = "http_server_failed"
		if err != nil {
			runErr = err
			a.updateServiceTelemetry(health.StatusDown, "http_server_failed", "The control-plane HTTP server stopped unexpectedly.", "Restart paperboat-server and inspect correlated telemetry.", health.RetryScheduled, time.Now().UTC().Add(time.Second))
		}
	case err := <-workerErrors:
		failureCode = "worker_failed"
		workerDone = true
		workerErr = err
		if err != nil && supportreport.ProjectFault(ctx, "paperboat-server", "service_lifecycle", "service_error", "service_failed", err).Cause != "context_canceled" {
			runErr = err
			a.updateServiceTelemetry(health.StatusDown, "worker_failed", "A required control-plane worker stopped unexpectedly.", "Restart paperboat-server and inspect correlated telemetry.", health.RetryScheduled, time.Now().UTC().Add(time.Second))
		}
	}

	a.beginShutdown()

	if runErr != nil && supportreport.ProjectFault(ctx, "paperboat-server", "service_lifecycle", "service_error", "service_failed", runErr).Cause != "context_canceled" && failureCode != "worker_failed" && a.supportReports != nil {
		captureLifecycleFailure(a.supportReports, "service_error", failureCode, runErr)
	}

	// Stop and join workers before closing the certificate hub or database. A
	// worker may still be holding an issuance/distribution reference after the
	// HTTP server has failed, so closing those components first creates a race
	// and can lose a terminal cleanup operation.
	cancelRun()
	workerShutdownCtx, cancelWorkerShutdown := context.WithTimeout(context.Background(), a.cfg.HTTP.ShutdownTimeout)
	if !workerDone {
		select {
		case workerErr = <-workerErrors:
			workerDone = true
		case <-workersDrained:
			workerDone = true
		case <-workerShutdownCtx.Done():
			runErr = errors.Join(runErr, fmt.Errorf("stop workers: %w", workerShutdownCtx.Err()))
		}
	}
	workerJoinErr := errors.Join(a.worker.Wait(workerShutdownCtx), listeners.Wait(workerShutdownCtx))
	if workerJoinErr != nil {
		runErr = errors.Join(runErr, fmt.Errorf("join workers: %w", workerJoinErr))
	}
	cancelWorkerShutdown()
	if workerErr != nil && supportreport.ProjectFault(ctx, "paperboat-server", "service_lifecycle", "service_error", "service_failed", workerErr).Cause != "context_canceled" && runErr == nil {
		runErr = workerErr
	}

	serverShutdownCtx, cancelServerShutdown := context.WithTimeout(context.Background(), a.cfg.HTTP.ShutdownTimeout)
	serverShutdownErr := a.server.Shutdown(serverShutdownCtx)
	cancelServerShutdown()
	if workerJoinErr != nil || serverShutdownErr != nil {
		// A child worker or HTTP handler may still hold the certificate hub or
		// database. Returning without closing those shared dependencies is safer
		// than racing live work; process teardown remains the final containment
		// boundary after a bounded graceful shutdown fails.
		if a.supportReports != nil {
			captureLifecycleFailure(a.supportReports, "service_shutdown", "service_failed", errors.Join(workerJoinErr, serverShutdownErr))
		}
		return errors.Join(runErr, serverShutdownErr)
	}
	var runtimeCloseErr error
	if a.certificateRuntime != nil {
		runtimeCloseErr = a.certificateRuntime.Close()
	}
	if runErr == nil || supportreport.ProjectFault(ctx, "paperboat-server", "service_lifecycle", "service_error", "service_failed", runErr).Cause == "context_canceled" {
		a.updateServiceTelemetry(health.StatusNotApplicable, "stopped", "Control-plane service stopped.", "", health.RetryNone, time.Time{})
	}
	// Error records still queued on the log bridge reach the reporter before it closes.
	flushLogs, cancelLogFlush := context.WithTimeout(context.Background(), 500*time.Millisecond)
	logging.Flush(flushLogs)
	cancelLogFlush()
	stopReportingAfterTelemetryDrain(telemetryEvents, stopReporting)
	databaseCloseErr := a.db.Close()
	if runtimeCloseErr != nil {
		return fmt.Errorf("close certificate runtime: %w", runtimeCloseErr)
	}
	if databaseCloseErr != nil {
		return fmt.Errorf("close database: %w", databaseCloseErr)
	}
	return runErr
}

// beginShutdown runs first on shutdown (F21-09): readiness reports not-ready and every held event wait
// gets its "no change" answer, so hosts wait again elsewhere before HTTP and workers stop.
func (a *App) beginShutdown() {
	if a.draining != nil {
		a.draining.Store(true)
	}
	if a.machineEvents != nil {
		a.machineEvents.Drain()
	}
}

// LogSink is where the process's log bridge (shared/logging) sends Error records.
func (a *App) LogSink() reporting.LogSink { return a.supportReports }

func stopReportingAfterTelemetryDrain(events *sharedtelemetry.EventLog, stopReporting func()) {
	if events != nil {
		_ = events.Close()
	}
	if stopReporting != nil {
		stopReporting()
	}
}

func captureLifecycleFailure(reporter *supportreport.Service, stage, code string, err error) supportreport.Fault {
	if reporter == nil || err == nil {
		return supportreport.Fault{}
	}
	ctx := context.Background()
	reference := supportreport.NewReference()
	ctx = serverdiagnostics.WithCorrelationID(ctx, "cor_server_lifecycle")
	ctx = supportreport.WithFailureIdentity(ctx, "", "", reference)
	ctx = reporter.Context(ctx, reference)
	fault := reporter.CaptureFailureWithStack(ctx, "paperboat-server", "service_lifecycle", stage, code, err, sentry.NewStacktrace())
	reporter.LogFault(ctx, slog.LevelError, "control-plane lifecycle failed", fault)
	return fault
}

func (a *App) updateServiceTelemetry(status health.HealthStatus, code, summary, repair string, retry health.RetryDecision, nextRetryAt time.Time) {
	if a == nil {
		return
	}
	if a.telemetryHealth != nil {
		_ = a.telemetryHealth.Update(health.HealthUpdate{Dimension: health.DimensionService, Status: status, Code: code, Summary: summary, RepairAction: repair, CorrelationID: "cor_server_lifecycle", Retry: retry, NextRetryAt: nextRetryAt})
	}
	if a.telemetryMetrics != nil {
		selected := "stopped"
		if status == health.StatusReady {
			selected = "running"
		} else if status == health.StatusDegraded || status == health.StatusDown {
			selected = "degraded"
		}
		uptime := uint64(0)
		if !a.telemetryStartedAt.IsZero() {
			elapsed := time.Since(a.telemetryStartedAt)
			if elapsed > 0 {
				uptime = uint64(elapsed.Seconds())
			}
		}
		for _, state := range []string{"running", "degraded", "stopped"} {
			value := uint64(0)
			if state == selected {
				value = uptime
			}
			_ = a.telemetryMetrics.SetGauge(telemetry.MetricServiceUptime, sharedmetrics.Labels{"state": state}, value)
		}
	}
	if a.telemetryEvents != nil {
		severity, outcome := sharedtelemetry.SeverityInfo, sharedtelemetry.OutcomeStateChange
		if status == health.StatusDegraded || status == health.StatusDown {
			severity, outcome = sharedtelemetry.SeverityError, sharedtelemetry.OutcomeFailed
		}
		_, _ = a.telemetryEvents.Record(sharedtelemetry.EventInput{At: time.Now().UTC(), Severity: severity, Component: health.DimensionService, Name: "service_lifecycle", Code: code, Outcome: outcome, Message: summary, CorrelationID: "cor_server_lifecycle", Retry: retry, NextRetryAt: nextRetryAt})
	}
}

type readinessChecker struct {
	// edition refuses readiness while the build's edition is not configured (nil: the core alone).
	edition func() error
	db      *db.DB
	// maintenance: a server that refuses everything is ready without a database, so the proxy keeps sending it requests.
	maintenance *maintenance.State
	// draining is set when shutdown starts, so the proxy stops sending new requests here (F21-09).
	draining *atomic.Bool
	// warmed, when set, holds readiness back until the warm-up ran: ready then means "answers in normal time".
	warmed *atomic.Bool
}

func (r readinessChecker) Ready(ctx context.Context) error {
	if r.draining.Load() {
		return fmt.Errorf("%w: shutting down", httpapi.ErrNotReady)
	}
	if r.warmed != nil && !r.warmed.Load() {
		return fmt.Errorf("%w: warming up", httpapi.ErrNotReady)
	}
	if _, on := r.maintenance.On(); on {
		return nil
	}
	if err := r.db.Ping(ctx); err != nil {
		return fmt.Errorf("database is not ready: %w", err)
	}

	if r.edition != nil {
		return r.edition()
	}
	return nil
}

// workerLeader elects the one instance that runs background workers (F21-04).
func workerLeader(store *db.DB, metrics *sharedmetrics.Metrics, logger *slog.Logger) *workers.PostgresLeader {
	host, _ := os.Hostname()
	return &workers.PostgresLeader{
		DB: store.Direct(), Instance: fmt.Sprintf("%s/%d", host, os.Getpid()), Version: buildinfo.Version,
		Retry: workers.LeaderRetry, Check: workers.LeaderCheck, Logger: logger,
		Mode: func(mode string) { setWorkerMode(metrics, mode) },
	}
}

func setWorkerMode(metrics *sharedmetrics.Metrics, mode string) {
	if metrics == nil {
		return
	}
	for _, m := range []string{"leader", "standby", "drained"} {
		value := uint64(0)
		if m == mode {
			value = 1
		}
		_ = metrics.SetGauge(telemetry.MetricWorkerMode, sharedmetrics.Labels{"mode": m}, value)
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
		case errors.Is(err, servernodes.ErrRemoved):
			logger.Warn("server node removed by an operator; heartbeat stopped")
		default:
			supportreport.CaptureStreak(ctx, &streak, "", "service_lifecycle", "service_error", "server_nodes_unavailable", fmt.Errorf("server node heartbeat: %w", err))
			logger.Warn("server node heartbeat failed", "error", err)
		}
	}
}
