package app

import (
	"context"
	"github.com/pinksaucepasta/paperboat/server/internal/clientupdate"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	"github.com/pinksaucepasta/paperboat/server/internal/jobmonitor"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workers"
	"github.com/pinksaucepasta/paperboat/shared/health"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
)

type Options struct {
	Config config.Config
	Logger *slog.Logger
	// Edition is what this build adds to the core.
	Edition Edition
	// CertificateRuntime is a fully composed managed-certificate lifecycle.
	// App owns it after New succeeds and closes it before the database on
	// shutdown. Supplying this is mutually exclusive with the legacy worker
	// and handler fields below.
	CertificateRuntime *tunnelv1.CertificateRuntime
	// CertificateWorker is supplied only by deployment composition that has
	// configured a real issuer, CAA policy, envelope-key resolver, and
	// authenticated edge distributor.  Nil keeps startup fail-closed without
	// inventing certificate material or provider credentials.
	CertificateWorker *tunnelv1.CertificateWorker
	// CertificateDistribution is the internal authenticated server-to-edge
	// transport used by the certificate worker's distributor. It is mounted
	// only on the edge-control handler and never exposed by the public API.
	CertificateDistribution http.Handler
}

type App struct {
	// restart is closed when the server should start again in place (ErrRestart).
	restart     <-chan struct{}
	maintenance *maintenance.State
	// updatePolicy names this server's version to pb and holds the oldest one it accepts.
	updatePolicy *clientupdate.Service
	draining     *atomic.Bool
	// warmed turns true once warm has run (readinessChecker reports not ready until then); warm primes the
	// pool and the heavy cutover queries.
	warmed               *atomic.Bool
	warm                 func(context.Context)
	machineEvents        *machineevents.Hub
	serve                func(context.Context, Running, func()) // the edition's Parts.Serve
	supportReports       *supportreport.Service
	healthMonitor        *jobmonitor.Monitor
	cfg                  config.Config
	logger               *slog.Logger
	db                   *db.DB
	flowLog              *flowlog.Service // its writes run beside their answers
	server               *http.Server
	worker               *workers.Supervisor
	listeners            *workers.Supervisor // per process, outlives a drain
	certificateRuntime   *tunnelv1.CertificateRuntime
	telemetryEvents      *sharedtelemetry.EventLog
	telemetryMetrics     *sharedmetrics.Metrics
	telemetryHealth      *health.HealthTracker
	telemetryHTTP        *telemetry.HTTPObserver
	telemetryDiagnostics *telemetry.Diagnostics
	telemetryProducer    *telemetry.Producer
	telemetryStartedAt   time.Time
}

// Handler and Store are the running server's API and database (server/ee/e2e measures them in process).
func (a *App) Handler() http.Handler { return a.server.Handler }
func (a *App) Store() *db.DB         { return a.db }
