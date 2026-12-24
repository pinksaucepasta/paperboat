// Command paperboat-edge runs the Paperboat edge: server-admitted connector carriers,
// route reconciliation, TLS HTTP/1.1, HTTP/2 and HTTP/3 ingress, certificate selection, usage
// accounting and node lifecycle. It reads a strict deployment document and serves private health and
// metrics on a loopback address.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/health"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/edge/internal/auth"
	"github.com/pinksaucepasta/paperboat/edge/internal/config"
	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	edgediagnostics "github.com/pinksaucepasta/paperboat/edge/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/edge/internal/handover"
	"github.com/pinksaucepasta/paperboat/edge/internal/maintenance"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	edgeruntime "github.com/pinksaucepasta/paperboat/edge/internal/runtime"
	"github.com/pinksaucepasta/paperboat/edge/internal/store"
	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/edge/internal/tlscert"
	"github.com/pinksaucepasta/paperboat/edge/internal/usage"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

var version = "development"

// commit is the 40-hex source commit, set by the image build; empty in a local build.
var commit string

func main() {
	reporter, err := reporting.NewOrDisabled("paperboat-edge")
	if err != nil {
		fmt.Fprintln(os.Stderr, "error reporting is off:", err)
	}
	ctx := reporting.WithSupportReference(context.Background(), reporting.Reference())
	if reporting.IsReportTest(os.Args[1:]) { // delivery self check: one event, no configuration, no listeners
		os.Exit(reporter.ReportTest(ctx, os.Stderr))
	}
	reportGoroutinePanics(ctx, reporter)
	// Error records become events too; the log output itself is unchanged.
	logging.SetDefault()
	stopLogReports := logging.Start(reporter)
	code := executeContext(ctx, reporter, os.Args[1:])
	safego.Hold() // a goroutine's panic is being reported with this reporter, and ends the process
	stopLogReports()
	reporter.Close()
	if len(os.Args) < 2 || os.Args[1] != "version" && os.Args[1] != "--version" {
		logReportingShutdown(ctx, reporter)
	}
	safego.Hold()
	os.Exit(code)
}

// reportGoroutinePanics reports a panic in a long-lived goroutine (see safego). The panic then ends the process as it
// always did, printing its own stack.
func reportGoroutinePanics(ctx context.Context, reporter *reporting.Reporter) {
	safego.SetReporter(func() {
		fault := reporter.CaptureFailure(ctx, "process_panic", reporting.PanicFailure{})
		if fault.CorrelationID != "" {
			fmt.Fprintf(os.Stderr, "paperboat-edge stopped after an internal process panic; support reference %s\n", fault.CorrelationID)
		}
	}, reporter.CloseContext)
}

type serviceFailure struct {
	error
	definition string
}

func (e serviceFailure) Error() string { return "edge service failed" }
func (e serviceFailure) Unwrap() error { return e.error }

func executeContext(ctx context.Context, reporter *reporting.Reporter, args []string) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			fault := reporter.CaptureFailure(ctx, "process_panic", reporting.PanicFailure{})
			if fault.CorrelationID == "" {
				fmt.Fprintln(os.Stderr, "paperboat-edge stopped after an internal process panic")
			} else {
				fmt.Fprintf(os.Stderr, "paperboat-edge stopped after an internal process panic; support reference %s\n", fault.CorrelationID)
			}
			code = 2
		}
	}()
	if err := runContext(ctx, args, reporter); err != nil {
		failure := serviceFailure{error: err, definition: "service_config"}
		var knownFailure serviceFailure
		if errors.As(err, &knownFailure) {
			failure = knownFailure
			if failure.definition == "" {
				failure.definition = "service_run"
			}
		}
		fault := reporter.CaptureFailure(ctx, failure.definition, failure.error)
		fmt.Fprintf(os.Stderr, "service failure stage=%s %s\n", failureStage(failure.definition), serviceDiagnostic(failure.error))
		if fault.CorrelationID != "" {
			fmt.Fprintf(os.Stderr, "paperboat-edge stopped; support reference %s\n", fault.CorrelationID)
		} else {
			fmt.Fprintln(os.Stderr, "paperboat-edge stopped; support reference unavailable")
		}
		return 1
	}
	return 0
}

func failureStage(definition string) string {
	switch definition {
	case "service_config", "service_build":
		return "configure"
	case "service_start":
		return "startup"
	case "service_shutdown":
		return "shutdown"
	default:
		return "serve"
	}
}

func versionLine() string {
	if commit == "" {
		return "paperboat-edge " + version
	}
	return "paperboat-edge " + version + " (revision " + commit + ")"
}

func runContext(processCtx context.Context, args []string, reporters ...*reporting.Reporter) error {
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		fmt.Fprintln(os.Stdout, versionLine())
		return nil
	}
	if generated, handled, err := selfhost.RuntimeArgs(args); handled {
		if err != nil {
			return err
		}
		args = generated
	}
	cfg, err := config.Parse(args)
	if err != nil {
		return err
	}
	if cfg.DeploymentPath == "" {
		return errors.New("deployment-config is required")
	}
	deployment, err := config.LoadDeployment(cfg.DeploymentPath)
	if err != nil {
		return serviceFailure{error: err, definition: "service_build"}
	}
	edgehttp.SetNode(config.NodeName(cfg, deployment), cfg.NodeID)
	var reporter *reporting.Reporter
	if len(reporters) > 0 {
		reporter = reporters[0]
	}
	// Every branded 5xx page a visitor gets is the tracker's, under the page's reference: one event per streak of the
	// path (file:line) that chose it, the shared streak and flood limits.
	edgehttp.SetErrorPageReporter(func(ctx context.Context, site string, cause error) {
		reporter.FailStreak(ctx, site, "error_page", cause)
	})
	// The error limits survive a restart beside the edge's durable state, so a crash loop gets no fresh allowance.
	reporter.PersistFloodState(filepath.Join(filepath.Dir(cfg.StatePath), reporting.FloodStateFile))
	// An install hands over (edge/internal/handover): the new process inherits the serving
	// process's sockets and epoch, and serves with the same stable carrier certificate.
	handoverDir := filepath.Dir(cfg.DeploymentPath)
	inheritance, err := handover.Inherit(handoverDir)
	if err != nil {
		return serviceFailure{error: err, definition: "service_build"}
	}
	epoch := ""
	if inheritance != nil {
		epoch = inheritance.Epoch
	}
	service, err := buildServiceWithReporter(cfg, deployment, reporter, epoch)
	if err != nil {
		if inheritance != nil {
			inheritance.Abort()
		}
		return serviceFailure{error: err, definition: "service_build"}
	}
	// Components run until Shutdown, not until the signal: the drain needs them serving.
	serving, endServing := context.WithCancel(processCtx)
	defer endServing()
	root, stop := signal.NotifyContext(processCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if inheritance != nil {
		service.Handover.SetSilent(true) // the serving process reports until it releases
		// The server sends each certificate once per epoch, so the serving process hands its over;
		// the routes' first reconcile needs them (the test host, 2026-11-05: "TLS certificate is not available").
		report := service.Handover.ImportCertificates(processCtx, inheritance.Certificates)
		inheritance.Certificates = nil
		fmt.Fprintf(os.Stderr, "handover certificates imported=%d dropped=%v\n", report.Imported, report.Dropped)
	}
	// A signal ends a start that waits for the server (awaitServer).
	stopWaiting := context.AfterFunc(root, endServing)
	err = service.Start(serving)
	stopWaiting()
	if err != nil {
		if inheritance != nil {
			inheritance.Abort()
		}
		return serviceFailure{error: err, definition: "service_start"}
	}
	if inheritance != nil {
		if err := takeOver(root, service, inheritance); err != nil {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
			defer cancel()
			return serviceFailure{error: errors.Join(err, service.Shutdown(shutdownCtx)), definition: "service_start"}
		}
	}
	go reporter.LogUnconfigured(serving, slog.New(slog.NewJSONHandler(os.Stderr, nil)), "paperboat-edge", reporting.UnconfiguredLogInterval)
	released := make(chan struct{})
	stopOffer, err := handover.Offer(handoverDir, service.Handover.Epoch, service.Handover.ExportCertificates, func() { close(released) })
	if err != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		return serviceFailure{error: errors.Join(err, service.Shutdown(shutdownCtx)), definition: "service_start"}
	}
	defer stopOffer()
	var runtimeErr error
	drainWindow := drainWindowFor(cfg.ShutdownTimeout)
	select {
	case <-root.Done():
	case <-released:
		// The replacement accepts and reports from now on; this process only drains.
		service.Handover.SetSilent(true)
		if service.Handover.ReleaseMesh != nil {
			service.Handover.ReleaseMesh()
		}
		if service.Handover.MoveTerminals != nil {
			service.Handover.MoveTerminals(terminalMoveGrace(drainWindow))
		}
		stop()
	case runtimeErr = <-service.Done():
		stop()
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	service.Handover.Drain(ctx, time.Now().Add(drainWindow))
	shutdownErr := service.Shutdown(ctx)
	if runtimeErr != nil {
		return serviceFailure{error: errors.Join(runtimeErr, shutdownErr), definition: "service_run"}
	}
	if shutdownErr != nil {
		return serviceFailure{error: shutdownErr, definition: "service_shutdown"}
	}
	return nil
}

// drainWindowFor is how long a stopping edge keeps serving open streams: half its shutdown bound, the rest
// is for Shutdown itself.
func drainWindowFor(shutdown time.Duration) time.Duration { return shutdown / 2 }

// terminalMoveGrace is how long a drain of the given window gives each host to move its carrier to the replacement (and
// so end its browser terminals as "moved" by itself) before the terminals still open are moved: half the window, at
// most 10 s (a carrier lands on the replacement within about 5 s), so the move always comes before the drain's end.
func terminalMoveGrace(drainWindow time.Duration) time.Duration {
	return min(drainWindow/2, 10*time.Second)
}

// handoverWarmTimeout bounds a replacement's warm-up; the serving process keeps serving meanwhile.
const handoverWarmTimeout = 30 * time.Second

// takeOver finishes an install handover once this process is warm: it has pulled its admissions
// (routes and certificates load during Start), so it asks the serving process to release and
// then accepts and reports itself.
func takeOver(ctx context.Context, service *edgeruntime.Service, inheritance *handover.Inheritance) error {
	warm, cancel := context.WithTimeout(ctx, handoverWarmTimeout)
	defer cancel()
	select {
	case <-service.Handover.Warm:
	case <-warm.Done():
		inheritance.Abort()
		return fmt.Errorf("%w: admissions not pulled before the warm-up deadline", handover.ErrHandover)
	}
	if err := inheritance.Ready(warm); err != nil {
		inheritance.Abort()
		return err
	}
	service.Handover.SetSilent(false)
	return nil
}

// buildServiceWithReporter builds the edge process; a non-empty epoch is the inherited process
// epoch of an install handover.
func buildServiceWithReporter(cfg config.Config, deployment config.Deployment, reporter *reporting.Reporter, epoch string) (*edgeruntime.Service, error) {
	return buildServiceAssembly(cfg, deployment, nil, reporter, epoch)
}

func buildServiceAssembly(cfg config.Config, deployment config.Deployment, carrier edgeruntime.Component, reporter *reporting.Reporter, inheritedEpoch string) (*edgeruntime.Service, error) {
	credential, err := readCredential(deployment.ControlCredentialFile)
	if err != nil {
		return nil, fmt.Errorf("load control credential: %w", err)
	}
	trust, err := edgeruntime.LoadTrust(deployment.JWKSFile, deployment.RevocationsFile, deployment.UsageSigningKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load trust: %w", err)
	}
	if trust.UsageEdgeNodeID != cfg.NodeID {
		return nil, fmt.Errorf("load trust: usage signing key is bound to edge node %q, configured node is %q", trust.UsageEdgeNodeID, cfg.NodeID)
	}
	trust.Snapshot.ConfigureRevocationFreshness(3*deployment.ControlInterval, time.Now)
	tlsConfig, err := controlTLS(deployment.ControlCAFile)
	if err != nil {
		return nil, fmt.Errorf("load control TLS: %w", err)
	}
	var controlTrace func(context.Context, string) (string, string, func(string, string))
	if reporter != nil {
		controlTrace = reporter.ControlTrace
	}
	// nodeReady is closed by nodeWorker once the server has recorded this process as ready.
	// Everything the server refuses from an unready node waits on it.
	nodeReady := make(chan struct{})
	// Empty when this node has no tunnel name (an address as its host, or no runtime domain): no tunnel then.
	tunnelHost, _ := carrierTunnelHost(deployment.ConnectorAdvertiseHost, deployment.RuntimeBaseDomain)
	maintenanceMode, err := maintenance.Open(filepath.Join(filepath.Dir(cfg.StatePath), "maintenance"))
	if err != nil {
		return nil, err
	}
	localHTTPS, err := edgehttp.ParseLocalHTTPS(os.Getenv(edgeports.LocalHTTPSEnv))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", edgeports.LocalHTTPSEnv, err)
	}
	client, err := control.NewHTTPClient(control.HTTPConfig{Dial: localHTTPS.Dial, Maintenance: maintenanceMode, CarrierTunnelHost: tunnelHost, NodeReady: nodeReady, BaseURL: deployment.ControlURL, Credential: credential, Timeout: deployment.ControlTimeout, TLS: tlsConfig, ControlTrace: controlTrace, ControlFailure: reporter.ControlFailure, ControlRecovered: reporter.ControlRecovered})
	if err != nil {
		return nil, fmt.Errorf("create control client: %w", err)
	}
	queue, err := restoreQueue(cfg.StatePath)
	if err != nil {
		return nil, fmt.Errorf("restore edge state: %w", err)
	}
	epoch, err := usage.NewCounterEpoch()
	if err != nil {
		return nil, fmt.Errorf("create counter epoch: %w", err)
	}
	// An install handover keeps the process epoch: the server, the hosts' admissions and the
	// carrier identities all name it, so the replacement is the same edge process to them.
	processEpoch := inheritedEpoch
	if processEpoch == "" {
		processEpoch, err = usage.NewCounterEpoch()
		if err != nil {
			return nil, fmt.Errorf("create process epoch: %w", err)
		}
	}
	// The active certificates survive a restart (tlscert/persist.go): the server sends each epoch its certificates
	// once, so a restarted edge would otherwise serve no TLS until the server stages them again.
	// A store that cannot be opened is reported and the edge runs memory-only, as before: not writing keys leaks
	// nothing, and a permissions slip must not turn a working edge into one that never starts.
	var certificatePersistence tlscert.Persistence
	certificateStore, err := tlscert.NewDiskStore(filepath.Join(filepath.Dir(cfg.StatePath), "certificates"))
	if err != nil {
		reportCertificateStore(reporter, "open", err)
	} else {
		certificatePersistence = certificateStore
	}
	certificateRegistry, err := tlscert.NewRegistry(tlscert.Config{Persistence: certificatePersistence, OnPersistError: func(operation string, err error) {
		reportCertificateStore(reporter, operation, err)
	}})
	if err != nil {
		return nil, fmt.Errorf("create TLS certificate registry: %w", err)
	}
	if certificateStore != nil {
		restoreCertificates(certificateRegistry, certificateStore, cfg.NodeID, reporter)
	}
	distributionAuthenticator, err := control.NewHMACDistributionAuthenticator(credential)
	if err != nil {
		return nil, fmt.Errorf("create TLS certificate distribution authenticator: %w", err)
	}
	certificateReceiver, err := tlscert.NewDistributionReceiver(tlscert.ReceiverConfig{
		Registry: certificateRegistry, NodeID: cfg.NodeID, ProcessEpoch: processEpoch,
		Authenticator: distributionAuthenticator,
	})
	if err != nil {
		return nil, fmt.Errorf("create TLS certificate distribution receiver: %w", err)
	}
	certificateClient, err := control.NewCertificateDistributionClient(client)
	if err != nil {
		_ = certificateReceiver.Close()
		return nil, fmt.Errorf("create TLS certificate distribution client: %w", err)
	}
	onDemandRequester, err := control.NewOnDemandCertificateRequester(certificateClient, cfg.NodeID, processEpoch)
	if err != nil {
		_ = certificateReceiver.Close()
		_ = certificateClient.Close()
		return nil, fmt.Errorf("create TLS on-demand certificate requester: %w", err)
	}
	certificateWorker, err := edgeruntime.NewCertificateDistributionWorker(edgeruntime.CertificateDistributionWorkerConfig{
		Reporter: reporter, Client: certificateClient, Receiver: certificateReceiver, NodeID: cfg.NodeID, ProcessEpoch: processEpoch,
		Interval: deployment.ControlInterval,
	})
	if err != nil {
		_ = certificateReceiver.Close()
		_ = certificateClient.Close()
		return nil, fmt.Errorf("create TLS certificate distribution worker: %w", err)
	}
	unavailableRoutes := &route.UnavailableHosts{}
	certificateSelector, err := edgeruntime.NewCertificateSelector(edgeruntime.CertificateSelectorConfig{
		Wildcard:          certificateRegistry,
		Source:            certificateRegistry,
		OnDemandRequester: onDemandRequester,
		OnDemandMatcher:   certificateRegistry,
		// A first handshake for a new name waits for its leaf, as certmagic does: an ACME
		// issuance takes seconds, and the server waits for one already in flight.
		HandshakeTimeout: 25 * time.Second,
	})
	if err != nil {
		_ = certificateReceiver.Close()
		_ = certificateClient.Close()
		return nil, fmt.Errorf("create TLS certificate broker: %w", err)
	}
	// The broker, receiver, registry, and distribution verifier all own
	// sensitive in-memory state. Until the assembly accepts ownership, every
	// later validation/constructor failure must close and wipe them. The
	// successful return disarms this guard because Assembly/DataPlane then
	// shuts the same components down in its normal lifecycle order.
	certificateOwned := true
	defer func() {
		if !certificateOwned {
			return
		}
		_ = certificateReceiver.Close()
		_ = certificateClient.Close()
	}()
	state := node.New(cfg.NodeID)
	manager, err := node.NewManager(state)
	if err != nil {
		return nil, fmt.Errorf("create node manager: %w", err)
	}
	routes := route.NewRegistry(deployment.PreviewBaseDomain, deployment.RuntimeBaseDomain)
	typedHealth, err := edgetelemetry.NewHealthTracker(time.Now)
	if err != nil {
		return nil, fmt.Errorf("create edge health tracker: %w", err)
	}
	typedEvents, err := sharedtelemetry.NewEventLog(1024)
	if err != nil {
		return nil, fmt.Errorf("create edge event log: %w", err)
	}
	eventLogOwned := true
	defer func() {
		if eventLogOwned {
			_ = typedEvents.Close()
		}
	}()
	typedMetrics := edgetelemetry.NewMetrics()
	telemetryLifecycle := newTelemetryLifecycle(typedHealth, typedMetrics, typedEvents)
	telemetryLifecycle.reporter = reporter
	telemetryLifecycle.usageQueue = queue.Stats
	routeTelemetry, err := route.NewCoreTelemetrySink(typedHealth, typedMetrics, typedEvents)
	if err != nil {
		return nil, fmt.Errorf("create route telemetry: %w", err)
	}
	canonicalRoutes, err := route.NewRegistryWithOptions("", "", route.GenerationRegistryOptions{TelemetrySink: telemetryLifecycle.routeSink(routeTelemetry)})
	if err != nil {
		return nil, fmt.Errorf("create canonical route registry: %w", err)
	}
	durableAdmissions, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: cfg.NodeID, ProcessEpoch: processEpoch})
	if err != nil {
		return nil, fmt.Errorf("create durable carrier admission registry: %w", err)
	}
	snapshotState := func() store.State {
		return store.State{Version: store.CurrentVersion, CounterEpoch: epoch, PendingUsage: queue.Snapshot()}
	}
	verifier := &auth.Verifier{Issuer: deployment.CredentialIssuer, NodeID: cfg.NodeID, Keys: trust.Snapshot, Revocations: trust.Snapshot, ClockSkew: 30 * time.Second}
	var ingressAuthority *control.IngressAuthority // set below; the preview registry asks it which route a host is admitted on
	previewRoutes, err := edgehttp.NewDataCarrierPreviewRegistry(edgehttp.DataCarrierPreviewRegistryConfig{BaseDomain: deployment.PreviewBaseDomain, ProcessEpoch: processEpoch, HostRoute: func(host string) string { return ingressAuthority.PreviewRouteID(host) }, AliasHosts: func() []string { return ingressAuthority.PreviewHostnames() }})
	if err != nil {
		return nil, fmt.Errorf("create endpoint route registry: %w", err)
	}
	runtimeExpected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: cfg.NodeID, ProcessEpoch: processEpoch})
	if err != nil {
		return nil, err
	}
	runtimeBaseDomain := deployment.RuntimeBaseDomain
	if deployment.SelfHosted {
		runtimeBaseDomain = ""
	}
	runtimeRoutes, err := edgehttp.NewDataCarrierPreviewRegistry(edgehttp.DataCarrierPreviewRegistryConfig{BaseDomain: runtimeBaseDomain, ProcessEpoch: processEpoch})
	if err != nil {
		return nil, err
	}
	browserTerminalHub := edgehttp.NewBrowserTerminalHub()
	browserTerminalHub.OnFailure = func(ctx context.Context, cause error) {
		if reporting.SupportReference(ctx) == "" {
			telemetryLifecycle.mu.Lock()
			processCtx := telemetryLifecycle.processCtx
			telemetryLifecycle.mu.Unlock()
			if processCtx != nil {
				ctx = reporting.WithSupportReference(ctx, reporting.SupportReference(processCtx))
			}
		}
		reporter.ObserveFailure(ctx, "browser_terminal_stream", cause)
	}
	tunnelWake := make(chan struct{}, 1)
	runtimeWorker := &edgeruntime.RuntimeCarrierWorker{Ready: nodeReady, OnTunnelsChanged: func() {
		client.RoutesChanged() // the wake's route pull must ask the server, not reuse an "unchanged" answer
		select {
		case tunnelWake <- struct{}{}:
		default: // a wake is already pending
		}
	}, Reporter: reporter, Source: client, Expected: runtimeExpected, CarrierTunnelHost: tunnelHost, Routes: runtimeRoutes, Endpoints: previewRoutes, BrowserTerminalHub: browserTerminalHub, Interval: deployment.ControlInterval, EndpointInterval: deployment.PreviewCarrierPollInterval(), Timeout: deployment.ControlTimeout,
		OnPull: func(pull uint64, admissions, previous int) {
			edgetelemetry.Log(context.Background(), sharedtelemetry.SeverityInfo, "runtime_admission_pull", sharedtelemetry.OutcomeSuccess, "pull", pull, "admissions", admissions, "previous", previous)
		}}
	accessorAdmissions, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: cfg.NodeID, ProcessEpoch: processEpoch})
	if err != nil {
		return nil, err
	}
	meter := &usage.Meter{Node: cfg.NodeID, Epoch: epoch, Counters: usage.NewCounters(), Queue: queue, KeyID: trust.UsageKeyID, PrivateKey: trust.UsagePrivateKey}
	telemetryLifecycle.usageCounters = meter.CounterPressure
	runtimeTransport, err := edgehttp.NewDataCarrierPreviewTransport(edgehttp.DataCarrierPreviewTransportConfig{Registry: runtimeRoutes, StreamOpenTimeout: deployment.ControlTimeout})
	if err != nil {
		return nil, err
	}
	// A request for a host whose carrier is still on the replaced process waits, bounded by that process's drain
	// deadline (it gets the host's GOAWAY then), for the host to re-attach here.
	routeGrace := func() time.Duration { return handover.RemainingAfterTakeover(drainWindowFor(cfg.ShutdownTimeout)) }
	ingressAuthority = &control.IngressAuthority{Client: client, NodeID: cfg.NodeID, ProcessEpoch: processEpoch}
	freeRequests := edgehttp.NewFreeRequestLimits()
	durableRoutes, err := edgehttp.NewDataCarrierRouteRegistry(edgehttp.DataCarrierRouteRegistryConfig{Usage: meter, IngressAuthority: ingressAuthority.Resolve, PublicTCPIdleTimeout: deployment.PublicTCPIdle(), AddressAllowed: ingressAuthority.AddressAllowed})
	if err != nil {
		return nil, fmt.Errorf("create durable carrier route registry: %w", err)
	}
	ingressAuthority.OnThrottled = durableRoutes.SetThrottled
	publicListenHost, publicListenPort, err := net.SplitHostPort(deployment.PublicHTTPSListenAddress)
	if err != nil {
		return nil, fmt.Errorf("parse public listener address: %w", err)
	}
	publicHTTPSPort, err := strconv.ParseUint(publicListenPort, 10, 16)
	if err != nil || publicHTTPSPort == 0 {
		return nil, fmt.Errorf("parse public listener port %q: want 1-65535", publicListenPort)
	}
	if publicListenHost == "" {
		publicListenHost = "::" // both address families; 0.0.0.0 would leave IPv6 clients out
	}
	publicPreviewAuthority := func(ctx context.Context, r edgehttp.DataCarrierPreviewRoute) (connectorprotocol.IngressDecision, error) {
		return ingressAuthority.ResolvePreview(ctx, r.PreviewID, r.Hostname, r.Revision, connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: r.Identity.AccountID, TunnelID: r.Identity.TunnelID, ConnectorID: r.Identity.ConnectorID, SessionID: r.Identity.SessionID, ProcessGeneration: r.Identity.ProcessGeneration, Generation: r.Identity.Generation, RouteID: r.RouteID, RequestID: "preview-authority", Kind: "http"})
	}
	previewHTTPSMatcher := edgehttp.NewPreviewCarrierRouteMatcher(previewRoutes)
	holdableName := func(host string) bool {
		host = strings.ToLower(host)
		for _, base := range []string{deployment.PreviewBaseDomain, deployment.TunnelBaseDomain, deployment.RuntimeBaseDomain} {
			if base != "" && strings.HasSuffix(host, "."+strings.ToLower(base)) {
				return true
			}
		}
		return false
	}
	publicTCP, err := edgehttp.NewPublicTCPListeners(edgehttp.PublicTCPListenerConfig{Local: localHTTPS, Maintenance: maintenanceMode, Entry: ingressAuthority.Entry, RouteGrace: routeGrace, HoldableName: holdableName, Moved: func(host string) bool {
		return previewRoutes.Moved(host) || runtimeRoutes.Moved(host) || durableRoutes.Moved(host, canonicalRoutes)
	}, OnFailure: reportPublicTCPFailure(reporter), PreviewHTTPSAuthority: func(ctx context.Context, host string) error {
		return previewHTTPSMatcher.AuthorizePublicHTTPS(ctx, host, publicPreviewAuthority)
	}, UnknownNameTLS: certificateSelector.WildcardTLSConfig(), ListenHost: publicListenHost, InfrastructureHostname: deployment.ConnectorAdvertiseHost, CarrierTunnelHostname: tunnelHost, Relay: ownRelay(deployment.SelfHosted, typedMetrics), Authority: ingressAuthority, Routes: durableRoutes, Interval: deployment.ControlInterval, StateDir: filepath.Dir(cfg.StatePath)})
	if err != nil {
		return nil, fmt.Errorf("configure public TCP listeners: %w", err)
	}
	maintenanceMode.OnChange(func() {
		if !maintenanceMode.On() {
			client.RoutesChanged()
			ingressAuthority.RetryNow()
		}
		publicTCP.Wake()
	})
	persistence := edgeruntime.Persistence{Path: cfg.StatePath, Restore: func(store.State) error { return nil }, Snapshot: snapshotState}
	carrierEndpoint, err := carrierEndpointFromDeployment(deployment)
	if err != nil {
		return nil, fmt.Errorf("parse carrier endpoints: %w", err)
	}
	if carrierEndpoint == nil {
		return nil, errors.New("parse carrier endpoints: canonical carrier endpoint is required")
	}
	carrierTrust, err := carrierServerTrust(deployment, cfg.NodeID, processEpoch, carrierEndpoint.Host, time.Now().UTC())
	if err != nil {
		return nil, fmt.Errorf("mint process carrier server trust: %w", err)
	}
	distributionPrivateKey, ok := carrierTrust.Certificate.PrivateKey.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("mint process carrier server trust: private key is not Ed25519")
	}
	distributionSigner, err := control.NewEd25519DistributionRequestSigner(control.DistributionProofSignerConfig{
		PrivateKey: distributionPrivateKey, NodeID: cfg.NodeID, ProcessEpoch: processEpoch,
	})
	if err != nil {
		return nil, fmt.Errorf("configure certificate distribution proof: %w", err)
	}
	if err := client.SetDistributionRequestSigner(distributionSigner); err != nil {
		return nil, fmt.Errorf("configure certificate distribution proof: %w", err)
	}
	carrierTrustLifetime, err := newCarrierTrustLifetime(carrierTrust.Certificate, time.Now().UTC())
	if err != nil {
		return nil, fmt.Errorf("schedule process carrier trust refresh: %w", err)
	}
	forwardSink := &forwardStats{NodeSink: client}
	nodeWorker := &edgeruntime.NodeWorker{Reporter: reporter, Manager: manager, Sink: forwardSink, Registration: control.NodeRegistration{NodeID: cfg.NodeID, EdgePool: cfg.EdgePool, Artifact: "paperboat-connector-v1", Protocol: "1.0", ProcessEpoch: processEpoch, Endpoint: control.ConnectorEndpoint{Host: deployment.ConnectorAdvertiseHost, TCPPort: carrierEndpoint.TCPPort, QUICPort: carrierEndpoint.QUICPort}, CarrierEndpoint: *carrierEndpoint, CarrierServerSPKISHA256: carrierTrust.SPKISHA256, CarrierServerCertificateChainPEM: carrierTrust.CertificateChainPEM, PublicHTTPSPort: uint16(publicHTTPSPort)}, Interval: deployment.ControlInterval, Ready: nodeReady, Metrics: nodeMetrics(), OnAnswer: func(answer control.NodeAnswer) error {
		if answer.IngressLimits == nil {
			return nil
		}
		freeRequests.Set(answer.IngressLimits.FreeRequests)
		return durableRoutes.SetIngressLimits(*answer.IngressLimits)
	}}
	routeWorker := &edgeruntime.RouteWorker{Quiet: client.Silent, NodeReady: nodeReady, Unavailable: unavailableRoutes, Reporter: reporter, Certificates: certificateRegistry, Registry: canonicalRoutes, LegacyRegistry: routes, Source: client, Observer: client, InvalidateIngressAuthority: func() { ingressAuthority.Invalidate(); publicTCP.Wake() }, State: state, NodeID: cfg.NodeID, ProcessEpoch: processEpoch, Carrier: durableRoutes, Wake: durableRoutes.Connected(), TunnelWake: tunnelWake, PublicTCP: publicTCP, DurableAdmissions: durableAdmissions, AccessorSource: client, AccessorAdmissions: accessorAdmissions, Interval: deployment.ControlInterval, DrainTimeout: deployment.ControlTimeout}
	usageWorker := &edgeruntime.UsageWorker{Reporter: reporter, Queue: queue, Sink: client, Prepare: meter, Persist: func() error { return store.Save(cfg.StatePath, snapshotState()) }, Interval: time.Second}
	trust.Snapshot.SetKeyRefresher(func(ctx context.Context) error {
		keys, err := client.JWKS(ctx)
		if err != nil {
			return err
		}
		return trust.Snapshot.ReplaceJWKS(keys)
	})
	controlDependency := &edgeruntime.ControlDependency{Reporter: reporter, Source: client, TrustSource: client, ApplyTrust: trust.Snapshot.ReplaceRevocations, ApplyJWKS: trust.Snapshot.ReplaceJWKS, NodeID: cfg.NodeID, Interval: deployment.ControlInterval}
	trusted, err := edgehttp.ParseTrustedProxies([]string{"127.0.0.1/32"}) // pbh's own Caddy, on loopback
	if err != nil {
		return nil, fmt.Errorf("parse edge trusted proxies: %w", err)
	}
	privateAccessAuthorizer, err := control.NewPrivateAccessGrantClient(client, cfg.NodeID, processEpoch)
	if err != nil {
		return nil, fmt.Errorf("create private access authorizer: %w", err)
	}
	// revalidatePrivate asks the server for a current decision for an admitted private connection's grant.
	revalidatePrivate := func(ctx context.Context, decision connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
		evidence := decision.NativeAuthorization
		if evidence == nil {
			return connectorprotocol.IngressDecision{}, connectorprotocol.ErrIngressDenied
		}
		result, err := privateAccessAuthorizer.RevalidatePrivateAccessGrant(ctx, evidence.Grant, evidence.Request, decision.DecisionID)
		if err != nil {
			return connectorprotocol.IngressDecision{}, err
		}
		if !result.Allowed || result.Ingress == nil {
			return connectorprotocol.IngressDecision{}, connectorprotocol.ErrIngressDenied
		}
		return *result.Ingress, nil
	}
	previewTransport, err := edgehttp.NewDataCarrierPreviewTransport(edgehttp.DataCarrierPreviewTransportConfig{Registry: previewRoutes, StreamOpenTimeout: deployment.ControlTimeout, IngressRegistry: durableRoutes, PrivateAuthority: revalidatePrivate, PublicAuthority: publicPreviewAuthority})
	if err != nil {
		return nil, fmt.Errorf("create preview carrier transport: %w", err)
	}
	routeMatcher := edgehttp.NewCompositeRouteMatcher(canonicalRoutes, routes, edgehttp.NewPreviewCarrierRouteMatcher(previewRoutes), edgehttp.NewPreviewCarrierRouteMatcher(runtimeRoutes))
	durableTransport, err := edgehttp.NewDataCarrierRouteTransport(edgehttp.DataCarrierRouteTransportConfig{Registry: durableRoutes, StreamOpenTimeout: deployment.ControlTimeout})
	if err != nil {
		return nil, fmt.Errorf("create durable carrier transport: %w", err)
	}
	carrierTelemetry, err := datacarrier.NewCarrierTelemetry(datacarrier.CarrierTelemetryConfig{
		Metrics: typedMetrics,
		Events:  typedEvents,
		Clock:   time.Now,
		Info: datacarrier.StreamInfo{
			IDs:                sharedtelemetry.SafeIDs{EdgeNodeID: cfg.NodeID},
			ReadDirection:      "ingress",
			WriteDirection:     "egress",
			CancellationReason: "shutdown",
		},
		Observe: func(ctx context.Context, operation, outcome, code string, duration time.Duration) {
			if reporter != nil {
				reporter.Observe(ctx, operation, outcome, code, reporting.SupportReference(ctx), duration)
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create carrier telemetry: %w", err)
	}
	previewRequestTelemetry, err := edgehttp.NewRequestTelemetry(edgehttp.RequestTelemetryConfig{
		Metrics: typedMetrics,
		Events:  typedEvents,
		Clock:   time.Now,
		Info: edgehttp.RequestInfo{
			IDs:       sharedtelemetry.SafeIDs{EdgeNodeID: cfg.NodeID},
			RouteKind: "preview_public_https_wss",
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create preview request telemetry: %w", err)
	}
	durableRequestTelemetry, err := edgehttp.NewRequestTelemetry(edgehttp.RequestTelemetryConfig{
		Metrics: typedMetrics,
		Events:  typedEvents,
		Clock:   time.Now,
		Info: edgehttp.RequestInfo{
			IDs:       sharedtelemetry.SafeIDs{EdgeNodeID: cfg.NodeID},
			RouteKind: "tunnel_https_wss",
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create durable request telemetry: %w", err)
	}
	previewForwarder := previewRequestTelemetry.RoundTripper(&carrierTelemetryRoundTripper{
		Next:      previewTransport,
		Telemetry: carrierTelemetry,
		RouteKind: "preview_public_https_wss",
		NodeID:    cfg.NodeID,
	})
	durableForwarder := durableRequestTelemetry.RoundTripper(&carrierTelemetryRoundTripper{
		Next:      durableTransport,
		Telemetry: carrierTelemetry,
		RouteKind: "tunnel_https_wss",
		NodeID:    cfg.NodeID,
	})
	privateConnections := edgehttp.NewPrivateAccessConnectionRegistry()
	privateConnections.Revalidate = revalidatePrivate
	var browserAccess *edgehttp.BrowserAccess
	if deployment.BrowserAccessEnabled {
		browserAccess = &edgehttp.BrowserAccess{Authority: &control.BrowserAccessClient{HTTP: client, NodeID: cfg.NodeID, ProcessEpoch: processEpoch}, SignInTimeout: deployment.ControlTimeout,
			OnFailure: func(ctx context.Context, cause error) { reportInternalFailure(ctx, reporter, cause) }}
		publicTCP.SetBrowserAccess(browserAccess)
	}
	inspectorAccess := &edgehttp.InspectorEdgeAccess{OnFailure: func(ctx context.Context, cause error) {
		if reporting.SupportReference(ctx) == "" {
			telemetryLifecycle.mu.Lock()
			processCtx := telemetryLifecycle.processCtx
			telemetryLifecycle.mu.Unlock()
			if processCtx != nil {
				ctx = reporting.WithSupportReference(ctx, reporting.SupportReference(processCtx))
			}
		}
		if !reportInternalFailure(ctx, reporter, cause) {
			reporter.ObserveFailure(ctx, "inspector_stream", cause)
		}
	}, Authority: &control.InspectorAccessClient{HTTP: client, NodeID: cfg.NodeID, ProcessEpoch: processEpoch}, Carriers: durableRoutes, PreviewCarriers: previewRoutes}
	gateway, err := edgehttp.NewGatewayWithTransports(edgehttp.Config{OnFailure: func(ctx context.Context, cause error) {
		if reporting.SupportReference(ctx) == "" {
			telemetryLifecycle.mu.Lock()
			processCtx := telemetryLifecycle.processCtx
			telemetryLifecycle.mu.Unlock()
			if processCtx != nil {
				ctx = reporting.WithSupportReference(ctx, reporting.SupportReference(processCtx))
			}
		}
		if reportInternalFailure(ctx, reporter, cause) {
			return
		}
		// The reporter keeps only the error's class (an unclassified failure is just "errorString"); the text, bounded, is what names
		// a one-off 502 afterwards, as the preview path already logs it (preview_carrier_request_failed). No headers, no bodies.
		if cause != nil {
			detail := cause.Error()
			if len(detail) > 300 {
				detail = detail[:300]
			}
			slog.Warn("tunnel_forward_failed", "reference", reporting.SupportReference(ctx), "error", detail)
		}
		reporter.ObserveFailure(ctx, "upstream_request", cause)
	}, RouteUnavailable: unavailableRoutes.Has, RouteGrace: routeGrace, SelfHosted: deployment.SelfHosted, RuntimeCarrierTransport: runtimeTransport, BrowserTerminalHub: browserTerminalHub, Throttles: durableRoutes.Throttles(), RuntimeUsage: meter, BrowserAccess: browserAccess, BrowserTerminal: &control.BrowserTerminalClient{HTTP: client, NodeID: cfg.NodeID, ProcessEpoch: processEpoch}, InspectorAccess: inspectorAccess, PreviewBaseDomain: deployment.PreviewBaseDomain, TunnelBaseDomain: deployment.TunnelBaseDomain, RuntimeBaseDomain: deployment.RuntimeBaseDomain, TrustedProxies: trusted, MaxHeaderBytes: deployment.MaxHeaderBytes, MaxBodyBytes: deployment.MaxBodyBytes, BodyIdleTimeout: deployment.RequestBodyIdle(), Routes: routeMatcher, PrivateAccessConnections: privateConnections, Readiness: previewReadiness{Canonical: previewRoutes, Fallback: routes}, PreviewPending: func(host string) bool {
		now := time.Now()
		return runtimeExpected.Expects(host, now)
	}, PreviewAdmitted: ingressAuthority.AdmitsPreview, PreviewOwnerOffline: ingressAuthority.OwnerOffline, TunnelOffline: ingressAuthority.TunnelOffline, ServerWithheld: ingressAuthority.Unavailable, HelperAccess: verifier, Revocations: trust.Snapshot, RevocationCheckInterval: deployment.ControlInterval, AddressAllowed: ingressAuthority.AddressAllowed, RequestLimited: ingressAuthority.RequestLimited, RouteListed: ingressAuthority.RouteListed, NavigationGated: ingressAuthority.NavigationGated, FreeRequests: freeRequests}, "", previewForwarder, durableForwarder)
	if err != nil {
		return nil, fmt.Errorf("create edge gateway: %w", err)
	}
	privateAccessBridge, err := edgehttp.NewPrivateAccessStreamBridge(edgehttp.PrivateAccessStreamBridgeConfig{
		Maintenance: maintenanceMode,
		IdleTimeout: deployment.PublicTCPIdle(),
		OnFailure: func(ctx context.Context, phase string, cause error) {
			if reporting.SupportReference(ctx) == "" {
				telemetryLifecycle.mu.Lock()
				processCtx := telemetryLifecycle.processCtx
				telemetryLifecycle.mu.Unlock()
				if processCtx != nil {
					ctx = reporting.WithSupportReference(ctx, reporting.SupportReference(processCtx))
				}
			}
			switch phase {
			case "private_stream_open", "private_stream_authorize", "private_stream_target", "private_stream_result", "private_stream_copy":
				reporter.ObserveFailure(ctx, phase, cause)
			}
		},
		Authorizer: privateAccessAuthorizer,
		Target: edgehttp.PrivateAccessRouteTarget{
			HTTP:       edgehttp.PrivateAccessHTTPTarget{Address: deployment.PrivateHTTPSListenAddress, Connections: privateConnections},
			Admissions: durableAdmissions, Carriers: durableRoutes,
		},
		AuthorizeTimeout: deployment.ControlTimeout, OpenTimeout: deployment.ControlTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("create private access stream bridge: %w", err)
	}
	gatewayRequestTelemetry, err := edgehttp.NewRequestTelemetry(edgehttp.RequestTelemetryConfig{
		Metrics: typedMetrics,
		Events:  typedEvents,
		Clock:   time.Now,
		Info: edgehttp.RequestInfo{
			IDs: sharedtelemetry.SafeIDs{EdgeNodeID: cfg.NodeID},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create gateway request telemetry: %w", err)
	}
	gatewayHandler := gatewayRequestTelemetry.Handler(publicIngressHandler(deployment.ConnectorAdvertiseHost, cfg.HealthAddress, edgehttp.Maintenance(maintenanceMode, gateway), reporter))
	carrierComponent := carrier
	var carrierService *datacarrier.HTTPService // nil when a test injects the component; the tunnel then refuses to=edge
	if carrierComponent == nil {
		carrierComponent, carrierService, err = newCarrierComponentWithTelemetry(deployment, carrierTrust.Certificate, durableAdmissions, accessorAdmissions, durableRoutes, privateAccessBridge, carrierTelemetry, reporter, routeWorker.Admitted(), runtimeWorker)
		if err != nil {
			return nil, err
		}
	}
	trackedCarrier := &trackedCarrierComponent{Component: carrierComponent}
	carrierComponent = trackedCarrier
	nodeWorker.Drain = trackedCarrier.Drain // an operator Drain reaches the edge in its heartbeat answer
	redirectHandler := portEightyHandler()
	gatewayHandler = installationChallenge(cfg.NodeID, deployment.ConnectorAdvertiseHost, credential, gatewayHandler)
	publicHandler, publicTLS := gatewayHandler, infrastructureTLS(deployment.ConnectorAdvertiseHost, carrierTrust.Certificate, certificateSelector.TLSConfig())
	if tunnelHost != "" {
		publicTLS = carrierTunnelTLS(tunnelHost, certificateSelector.WildcardTLSConfig(), publicTLS)
		if publicHandler, err = withCarrierTunnel(carrierTunnelSpec{host: tunnelHost, carrier: carrierService, metrics: typedMetrics}, gatewayHandler); err != nil {
			if carrierService != nil {
				_ = carrierService.Close()
			}
			return nil, fmt.Errorf("configure the HTTPS carrier tunnel: %w", err)
		}
	}
	forwarding, err := newForwardComponent(forwardSpec{deployment: deployment, nodeID: cfg.NodeID, epoch: processEpoch, certificate: carrierTrust.Certificate, client: client, ready: nodeReady,
		held: forwardHeld{matcher: routeMatcher, durable: durableRoutes, assignments: canonicalRoutes, authority: ingressAuthority}, public: publicTCP, metrics: typedMetrics, reporter: reporter, stats: forwardSink})
	if err != nil {
		return nil, fmt.Errorf("create node forwarding: %w", err)
	}
	var usageComponent edgeruntime.Component = usageWorker
	if forwarding != nil {
		// A forwarding node listens on every public TCP and UDP tunnel port its peers hold, up to the whole range.
		warnIfFileLimitLow(2 * (edgeports.PublicTCPMax - edgeports.PublicTCPMin + 1))
		usageComponent = componentPair{first: usageWorker, second: forwarding} // starts last, stops right after the carriers
	}
	var peerDatagrams edgeruntime.DatagramPeers
	if forwarding != nil {
		peerDatagrams = forwarding.mesh
	}
	assembly, err := edgeruntime.NewAssembly(edgeruntime.AssemblySpec{HTTP3Datagrams: peerDatagrams, Reporter: reporter, Persistence: persistence, Control: componentPair{first: awaitServer{client: client, interval: deployment.ControlInterval}, second: controlDependency}, Carrier: carrierComponent, Certificates: certificateWorker, Runtime: runtimeWorker, Node: nodeWorker, Routes: componentPair{first: ingressAuthority, second: routeWorker}, PublicTCP: publicTCP, Usage: usageComponent, GatewayAddress: deployment.PublicHTTPSListenAddress, GatewayHandler: publicHandler, GatewayTLS: publicTLS, HTTP3Admit: publicTCP.AdmitHTTP3, GatewayWrapListener: func(listener net.Listener) (net.Listener, error) {
		return publicTCP.WrapTLSListener(listener, func(host string) bool {
			if host == deployment.ConnectorAdvertiseHost {
				return true
			}
			return routeMatcher.HasHTTPSHostname(host)
		}, func(host string) bool {
			return durableRoutes.HasAdmittedHTTPSHostname(host, canonicalRoutes) ||
				previewHTTPSMatcher.HasAdmittedHTTPSHostname(host) ||
				(!deployment.SelfHosted && edgehttp.NewPreviewCarrierRouteMatcher(runtimeRoutes).HasAdmittedHTTPSHostname(host))
		})
	}, GatewayMaxHeaderBytes: int(deployment.MaxHeaderBytes), PrivateAddress: deployment.PrivateHTTPSListenAddress, PrivateHandler: gatewayHandler, PrivateTLS: certificateSelector.TLSConfig(), RedirectAddress: deployment.PublicHTTPListenAddress, RedirectHandler: ingressAuthority.HTTP01Handler(redirectHandler)})
	if err != nil {
		if carrierService != nil {
			_ = carrierService.Close()
		}
		return nil, err
	}
	healthHandler, err := edgediagnostics.NewHandler(edgediagnostics.Sources{
		Node:           state.Snapshot,
		Sessions:       func() int { return durableRoutes.Stats().Sessions },
		SessionRoutes:  func() int { return durableRoutes.Stats().Routes },
		ActiveStreams:  func() uint32 { return durableRoutes.Stats().ActiveStreams },
		RouteCount:     durableAdmissions.RouteCount,
		Usage:          queue.Stats,
		ControlErr:     nodeWorker.LastError,
		RouteErr:       routeWorker.LastError,
		UsageErr:       usageWorker.LastError,
		CarrierRunning: trackedCarrier.running.Load,
		Traffic:        meter.Counters.Snapshot,
		Health:         typedHealth.Snapshot,
		Lifecycle:      typedEvents.Snapshot,
		TypedMetrics:   typedMetrics.Snapshot,
		TelemetryDrops: func() uint64 { return canonicalRoutes.TelemetryDrops() + typedEvents.DroppedEvents() },

		ReportingEnabled: reporter.Enabled(), ReportingRequired: reporting.Required(),
	})
	if err != nil {
		if carrierService != nil {
			_ = carrierService.Close()
		}
		return nil, fmt.Errorf("create private diagnostics handler: %w", err)
	}
	service := edgeruntime.New(cfg, state, telemetryLifecycle, assembly, carrierTrustLifetime, telemetryReady{lifecycle: telemetryLifecycle})
	service.Reporter = reporter
	service.Handover = edgeruntime.Handover{Epoch: processEpoch, Drain: assembly.Drain, MoveTerminals: browserTerminalHub.HandOver, SetSilent: client.SetSilent, Warm: edgeruntime.AllClosed(runtimeWorker.Pulled(), ingressAuthority.Warm(), routeWorker.Admitted()),
		ExportCertificates: certificateRegistry.ExportEncoded,
		ImportCertificates: func(ctx context.Context, records [][]byte) tlscert.ImportReport {
			return certificateRegistry.ImportEncoded(ctx, cfg.NodeID, processEpoch, records)
		}}
	if forwarding != nil {
		// The replacement links to every peer before the old process releases (forward.Mesh.Linked, Release).
		service.Handover.Warm = edgeruntime.AllClosed(service.Handover.Warm, forwarding.mesh.Linked())
		service.Handover.ReleaseMesh = forwarding.mesh.Release
	}
	if err := service.SetHealthHandler(healthHandler); err != nil {
		if carrierService != nil {
			_ = carrierService.Close()
		}
		return nil, err
	}
	certificateOwned = false
	eventLogOwned = false
	return service, nil
}

func carrierEndpointFromDeployment(deployment config.Deployment) (*control.ConnectorEndpoint, error) {
	if deployment.CarrierTCPListenAddress == "" || deployment.CarrierQUICListenAddress == "" {
		return nil, errors.New("both dedicated carrier listeners are required")
	}
	_, tcpPortText, err := net.SplitHostPort(deployment.CarrierTCPListenAddress)
	if err != nil {
		return nil, errors.New("carrier TCP listener is invalid")
	}
	_, quicPortText, err := net.SplitHostPort(deployment.CarrierQUICListenAddress)
	if err != nil {
		return nil, errors.New("carrier QUIC listener is invalid")
	}
	tcpPort, err := strconv.ParseUint(tcpPortText, 10, 16)
	if err != nil || tcpPort == 0 {
		return nil, errors.New("carrier TCP port is invalid")
	}
	quicPort, err := strconv.ParseUint(quicPortText, 10, 16)
	if err != nil || quicPort == 0 {
		return nil, errors.New("carrier QUIC port is invalid")
	}
	if tcpPort == quicPort {
		return nil, errors.New("carrier TCP and QUIC ports must differ")
	}
	if deployment.ConnectorAdvertiseHost == "" {
		return nil, errors.New("carrier advertised host is required")
	}
	return &control.ConnectorEndpoint{Host: deployment.ConnectorAdvertiseHost, TCPPort: uint16(tcpPort), QUICPort: uint16(quicPort)}, nil
}

type carrierTelemetryRoundTripper struct {
	Next      http.RoundTripper
	Telemetry *datacarrier.CarrierTelemetry
	RouteKind string
	NodeID    string
}

func (t *carrierTelemetryRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || t.Next == nil {
		return nil, edgehttp.ErrInvalidRequestTelemetry
	}
	if request == nil {
		return t.Next.RoundTrip(request)
	}
	if t.Telemetry == nil {
		return t.Next.RoundTrip(request)
	}

	var response *http.Response
	stream, err := t.Telemetry.Open(request.Context(), t.streamInfo(request), func(ctx context.Context) (io.ReadWriteCloser, error) {
		result, roundTripErr := t.Next.RoundTrip(request.WithContext(ctx))
		if roundTripErr != nil {
			if result != nil && result.Body != nil {
				_ = result.Body.Close()
			}
			return nil, roundTripErr
		}
		if result == nil {
			return nil, errors.New("carrier transport returned no response")
		}
		if result.Body == nil {
			result.Body = http.NoBody
		}
		response = result
		return &carrierResponseStream{body: result.Body}, nil
	})
	if err != nil {
		return nil, err
	}
	if response == nil {
		_ = stream.Close()
		return nil, errors.New("carrier telemetry opened without a response")
	}
	response.Body = stream
	return response, nil
}

func (t *carrierTelemetryRoundTripper) streamInfo(request *http.Request) datacarrier.StreamInfo {
	protocol, kind := "https", "https"
	if request != nil && strings.EqualFold(strings.TrimSpace(request.Header.Get("Upgrade")), "websocket") {
		protocol, kind = "websocket", "websocket"
	}
	correlationID := "correlation_" + uuid.NewString()
	info := datacarrier.StreamInfo{
		IDs:           sharedtelemetry.SafeIDs{EdgeNodeID: t.NodeID},
		CorrelationID: correlationID, RouteKind: t.RouteKind,
		Protocol: protocol, Kind: kind, ReadDirection: "ingress", WriteDirection: "egress",
		CancellationReason: "shutdown",
	}
	if request == nil {
		return info
	}
	if requestInfo, ok := edgehttp.RequestTelemetryInfo(request.Context()); ok {
		info.VisitorOwned = true
		if requestInfo.IDs != (sharedtelemetry.SafeIDs{}) {
			info.IDs = requestInfo.IDs
		}
		if requestInfo.Generations != (sharedtelemetry.Generations{}) {
			info.Generations = requestInfo.Generations
		}
		if requestInfo.CorrelationID != "" {
			info.CorrelationID = requestInfo.CorrelationID
		}
		if requestInfo.RouteKind != "" {
			info.RouteKind = requestInfo.RouteKind
		}
		if requestInfo.Protocol != "" {
			info.Protocol = requestInfo.Protocol
		}
	}
	return info
}

type carrierResponseStream struct{ body io.ReadCloser }

func (s *carrierResponseStream) Read(payload []byte) (int, error) {
	if s == nil || s.body == nil {
		return 0, io.EOF
	}
	return s.body.Read(payload)
}

// Write carries the client's bytes to an upgraded (101) response; an ordinary
// response body is read-only.
func (s *carrierResponseStream) Write(payload []byte) (int, error) {
	if s != nil {
		if writer, ok := s.body.(io.Writer); ok {
			return writer.Write(payload)
		}
	}
	return 0, io.ErrClosedPipe
}

func (s *carrierResponseStream) Close() error {
	if s == nil || s.body == nil {
		return nil
	}
	return s.body.Close()
}

type telemetryLifecycle struct {
	health     *health.HealthTracker
	metrics    *sharedmetrics.Metrics
	events     *sharedtelemetry.EventLog
	clock      func() time.Time
	reporter   *reporting.Reporter
	usageQueue func() usage.QueueStats
	// usageCounters is the counters held and their limit.
	usageCounters func() (held, limit int)

	mu           sync.Mutex
	started      bool
	ready        bool
	closed       bool
	startedAt    time.Time
	metricCancel context.CancelFunc
	metricDone   chan struct{}
	processCtx   context.Context
}

func newTelemetryLifecycle(healthTracker *health.HealthTracker, metrics *sharedmetrics.Metrics, events *sharedtelemetry.EventLog) *telemetryLifecycle {
	return &telemetryLifecycle{health: healthTracker, metrics: metrics, events: events, clock: time.Now}
}

func (l *telemetryLifecycle) Start(ctx context.Context) error {
	if l == nil {
		return errors.New("telemetry lifecycle is unavailable")
	}
	if ctx == nil {
		return errors.New("telemetry lifecycle context is nil")
	}
	if err := ctx.Err(); err != nil {
		_ = l.closeEventLog(context.Background())
		return err
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return errors.New("telemetry lifecycle is closed")
	}
	if l.started {
		l.mu.Unlock()
		return errors.New("telemetry lifecycle already started")
	}
	l.started = true
	l.processCtx = ctx
	l.startedAt = l.now()
	if l.reporter != nil {
		var metricCtx context.Context
		metricCtx, l.metricCancel = context.WithCancel(ctx)
		l.metricDone = make(chan struct{})
		go l.runMetricExport(metricCtx)
	}
	l.mu.Unlock()
	if err := l.updateHealth(health.StatusDegraded, "service_starting", "Edge service is starting.", "Wait for the edge service to become ready.", health.RetryWaitForChange); err != nil {
		_ = l.Shutdown(context.Background())
		return err
	}
	return l.record("edge_service_starting", sharedtelemetry.SeverityInfo, sharedtelemetry.OutcomeStateChange, "Edge service startup began.")
}

func (l *telemetryLifecycle) MarkReady(ctx context.Context) error {
	if l == nil {
		return errors.New("telemetry lifecycle is unavailable")
	}
	if ctx == nil {
		return errors.New("telemetry lifecycle context is nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	if l.closed || !l.started {
		l.mu.Unlock()
		return errors.New("telemetry lifecycle is not running")
	}
	if l.ready {
		l.mu.Unlock()
		return nil
	}
	l.ready = true
	l.mu.Unlock()
	if err := l.updateHealth(health.StatusReady, "service_ready", "Edge service is ready.", "No action is required.", health.RetryNone); err != nil {
		return err
	}
	return l.record("edge_service_ready", sharedtelemetry.SeverityInfo, sharedtelemetry.OutcomeStateChange, "Edge service became ready.")
}

func (l *telemetryLifecycle) Shutdown(ctx context.Context) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	started := l.started
	cancel, done := l.metricCancel, l.metricDone
	l.mu.Unlock()
	var failures []error
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
			failures = append(failures, ctx.Err())
		}
	}
	if len(failures) == 0 {
		l.exportMetrics(l.processCtx)
	}
	if started {
		if err := l.updateHealth(health.StatusDown, "service_shutdown", "Edge service is shutting down.", "Start the edge service again when it is needed.", health.RetryNotRetryable); err != nil {
			failures = append(failures, err)
		}
		if err := l.record("edge_service_shutdown", sharedtelemetry.SeverityInfo, sharedtelemetry.OutcomeStateChange, "Edge service shutdown began."); err != nil {
			failures = append(failures, err)
		}
	}
	if err := l.closeEventLog(ctx); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// routeSink borrows the service invocation context without changing route identity.
func (l *telemetryLifecycle) routeSink(core route.RouteTelemetrySink) route.RouteTelemetrySink {
	return route.RouteTelemetrySinkFunc(func(record route.RouteTelemetryRecord) error {
		input, err := record.EventInput()
		if err != nil {
			return err
		}
		l.mu.Lock()
		ctx := l.processCtx
		l.mu.Unlock()
		if ctx == nil {
			ctx = context.Background()
		}
		reference := reporting.SupportReference(ctx)
		if reference == "" {
			reference = reporting.Reference()
		}
		// The private in-memory record keeps its resource correlation and IDs.
		// Export only producer-owned lifecycle labels and the invocation reference.
		level := slog.LevelInfo
		if input.Severity == sharedtelemetry.SeverityError {
			level = slog.LevelError
		} else if input.Severity == sharedtelemetry.SeverityWarn {
			level = slog.LevelWarn
		} else if input.Severity == sharedtelemetry.SeverityDebug {
			level = slog.LevelDebug
		}
		logging.JSON(os.Stderr).Log(ctx, level, "route_lifecycle",
			"schema", sharedtelemetry.EventSchemaV1, "at", record.At, "severity", string(input.Severity),
			"component", "paperboat-edge", "operation", "route_lifecycle", "name", input.Name,
			"code", input.Code, "outcome", string(input.Outcome), "retry", string(input.Retry),
			"support_reference", reference, "correlation_id", reference)
		l.reporter.Observe(ctx, "route_lifecycle", string(input.Outcome), input.Code, reference, -1)
		return core.RecordRouteTelemetry(record)
	})
}

func (l *telemetryLifecycle) runMetricExport(ctx context.Context) {
	defer safego.Report()
	defer close(l.metricDone)
	ticker := time.NewTicker(reporting.SnapshotInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.exportMetrics(ctx)
		}
	}
}
func (l *telemetryLifecycle) exportMetrics(ctx context.Context) {
	if l == nil || l.reporter == nil || l.metrics == nil {
		return
	}
	l.reporter.ExportDrops(ctx)
	snapshots := make([]reporting.Snapshot, 0)
	for _, sample := range l.metrics.Snapshot() {
		labels := make(map[string]string, len(sample.Labels))
		for _, label := range sample.Labels {
			labels[label.Name] = label.Value
		}
		switch sample.Kind {
		case sharedmetrics.Counter:
			snapshots = append(snapshots, reporting.Snapshot{Name: sample.Name, Kind: "counter", Value: float64(sample.Value), Labels: labels})
		case sharedmetrics.Gauge:
			snapshots = append(snapshots, reporting.Snapshot{Name: sample.Name, Kind: "gauge", Value: float64(sample.Value), Labels: labels})
		case sharedmetrics.Histogram:
			snapshots = append(snapshots, reporting.Snapshot{Name: sample.Name, Kind: "histogram_sum", Value: sample.Sum, Labels: labels}, reporting.Snapshot{Name: sample.Name, Kind: "histogram_count", Value: float64(sample.Count), Labels: labels})
		}
	}
	if l.usageQueue != nil {
		pending := l.usageQueue()
		snapshots = append(snapshots, reporting.Snapshot{Name: edgetelemetry.MetricQueueDepth, Kind: "gauge", Value: float64(pending.Reports), Labels: map[string]string{"queue": "usage"}})
		if usageQueueDeep(pending) {
			l.reporter.Observe(ctx, "backlog", "failed", "capacity", "", -1)
		}
	}
	// Counters at their limit are all undelivered: streams are still served, delivery is behind.
	if l.usageCounters != nil {
		if held, limit := l.usageCounters(); held >= limit {
			l.reporter.Observe(ctx, "backlog", "failed", "capacity", "", -1)
		}
	}
	l.reporter.MetricSnapshots(ctx, snapshots)
}

// usageQueueDeep is the alert threshold: half the queue is pending, so delivery is falling behind.
func usageQueueDeep(stats usage.QueueStats) bool {
	return stats.MaxReports > 0 && stats.Reports*2 >= stats.MaxReports
}

func (l *telemetryLifecycle) updateHealth(status health.HealthStatus, code, summary, repair string, retry health.RetryDecision) error {
	if l == nil || l.health == nil {
		return nil
	}
	return l.health.Update(health.HealthUpdate{
		Dimension: health.DimensionService, Status: status, Code: code,
		Summary: summary, RepairAction: repair, CorrelationID: l.correlation(), Retry: retry,
	})
}

func (l *telemetryLifecycle) record(name string, severity sharedtelemetry.EventSeverity, outcome sharedtelemetry.EventOutcome, message string) error {
	code := ""
	switch name {
	case "edge_service_starting":
		code = "ok"
	case "edge_service_ready":
		code = "ready"
	case "edge_service_shutdown":
		code = "shutdown"
	}
	if l != nil && code != "" {
		serviceEvent(l.processCtx, l.reporter, code, 0)
	}
	if l == nil || l.events == nil {
		return nil
	}
	_, _, err := l.events.TryRecord(sharedtelemetry.EventInput{
		At: l.now(), Severity: severity, Component: health.DimensionService,
		Name: name, Code: name, Outcome: outcome, Message: message,
		CorrelationID: l.correlation(), Retry: health.RetryNone,
	})
	return err
}

func (l *telemetryLifecycle) closeEventLog(ctx context.Context) error {
	if l == nil || l.events == nil {
		return nil
	}
	flushErr := l.events.Flush(ctx)
	closeErr := l.events.Close()
	return errors.Join(flushErr, closeErr)
}

func (l *telemetryLifecycle) now() time.Time {
	at := time.Now().UTC()
	if l != nil && l.clock != nil {
		at = l.clock().UTC()
	}
	if at.IsZero() {
		return time.Now().UTC()
	}
	return at
}

type telemetryReady struct{ lifecycle *telemetryLifecycle }

func (r telemetryReady) Start(ctx context.Context) error {
	if r.lifecycle == nil {
		return errors.New("telemetry lifecycle is unavailable")
	}
	return r.lifecycle.MarkReady(ctx)
}

func (telemetryReady) Shutdown(context.Context) error { return nil }

func controlTLS(caPath string) (*tls.Config, error) {
	if caPath == "" {
		return &tls.Config{MinVersion: tls.VersionTLS13}, nil
	}
	data, err := os.ReadFile(caPath)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, errors.New("control CA file contains no certificates")
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool}, nil
}

func restoreQueue(path string) (*usage.Queue, error) {
	saved, err := store.Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return usage.NewQueue(usage.QueueReports, usage.QueueBytes)
	}
	if err != nil {
		return nil, err
	}
	return usage.RestoreQueue(saved.PendingUsage, usage.QueueReports, usage.QueueBytes)
}

func readCredential(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("read control credential metadata: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return "", errors.New("invalid control credential file")
	}
	data, err := os.ReadFile(path)
	value := strings.TrimSpace(string(data))
	if err != nil {
		return "", fmt.Errorf("read control credential: %w", err)
	}
	if len(value) < 32 || len(value) > 8192 {
		return "", errors.New("invalid control credential file")
	}
	return value, nil
}

// SDK drain is local completion of export attempts; receipt remains unconfirmed.
func reportCertificateStore(reporter *reporting.Reporter, operation string, err error) {
	if reporter != nil {
		// Once a process (load) or once a streak (save): names served from this store fail TLS after a restart until
		// the server delivers them again.
		reporter.FailStreak(context.Background(), operation, "certificate_distribution", fmt.Errorf("%s the persisted TLS certificates: %w", operation, err))
	}
}

// restoreCertificates serves the previous process's certificates until the server delivers this epoch's. A store
// that cannot be read is reported and the edge starts without them, as a first start does.
func restoreCertificates(registry *tlscert.Registry, store *tlscert.DiskStore, nodeID string, reporter *reporting.Reporter) {
	records, unsafe, err := store.Load()
	if err != nil {
		reportCertificateStore(reporter, "load", err)
		return
	}
	report := registry.RestoreEncoded(context.Background(), nodeID, records)
	fmt.Fprintf(os.Stderr, "persisted certificates restored=%d dropped=%v unsafe=%d\n", report.Imported, report.Dropped, unsafe)
}

func logReportingShutdown(ctx context.Context, reporter *reporting.Reporter) {
	level := slog.LevelInfo
	if reporter.FlushStatus() == "timed_out" || reporter.SDKSubmissionsDropped() != 0 || reporter.SDKHTTPFailures() != 0 {
		level = slog.LevelWarn
	}
	severity := "info"
	if level == slog.LevelWarn {
		severity = "warning"
	}
	reference := reporting.SupportReference(ctx)
	logging.JSON(os.Stderr).Log(ctx, level, "reporting_shutdown",
		"schema", sharedtelemetry.EventSchemaV1, "at", time.Now().UTC(), "severity", severity, "name", "reporting_shutdown", "outcome", "state_change", "component", "paperboat-edge",
		"operation", "service_lifecycle", "stage", "shutdown", "code", "telemetry_shutdown",
		"support_reference", reference, "correlation_id", reference,
		"flush_status", reporter.FlushStatus(), "sdk_http_failures", reporter.SDKHTTPFailures(), "sdk_http_refused", reporter.ExportRefusal(),
		"sdk_submissions_dropped", reporter.SDKSubmissionsDropped(), "delivery", "unconfirmed")
}

func (l *telemetryLifecycle) correlation() string {
	if reference := reporting.SupportReference(l.processCtx); reference != "" {
		return reference
	}
	return "correlation_" + uuid.NewString()
}

func serviceEvent(ctx context.Context, reporter *reporting.Reporter, code string, duration time.Duration) {
	if code != "ok" && code != "ready" && code != "shutdown" {
		return
	}
	reference := reporting.SupportReference(ctx)
	if reference == "" {
		reference = reporting.Reference()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	logging.JSON(os.Stderr).InfoContext(ctx, "edge_service_lifecycle",
		"schema", sharedtelemetry.EventSchemaV1, "at", time.Now().UTC(), "severity", "info",
		"component", "paperboat-edge", "operation", "service_lifecycle", "stage", "serve",
		"name", "edge_service_lifecycle", "code", code, "outcome", "success",
		"support_reference", reference, "correlation_id", reference)
	reporter.Observe(ctx, "service_lifecycle", "success", code, reference, duration)
}

// componentPair starts first then second and shuts them down in reverse order.
// awaitServer holds the start while the server is in maintenance. The public listeners are open already.
type awaitServer struct {
	client   *control.HTTPClient
	interval time.Duration
}

func (a awaitServer) Start(ctx context.Context) error { return a.client.AwaitServer(ctx, a.interval) }
func (a awaitServer) Shutdown(context.Context) error  { return nil }

type componentPair struct{ first, second edgeruntime.Component }

func (p componentPair) Start(ctx context.Context) error {
	if err := p.first.Start(ctx); err != nil {
		return err
	}
	if err := p.second.Start(ctx); err != nil {
		return errors.Join(err, p.first.Shutdown(ctx))
	}
	return nil
}

func (p componentPair) Shutdown(ctx context.Context) error {
	return errors.Join(p.second.Shutdown(ctx), p.first.Shutdown(ctx))
}

// portEightyHandler answers what the edge's own HTTP-01 handler did not: an ACME validation for a
// name the edge serves comes from a server behind the tunnel (Caddy, Traefik, Coolify) trying to get
// a certificate it does not need. It gets a 404 whose text its ACME client logs, never a redirect that
// would let it obtain a certificate for the edge's name. Everything else goes to HTTPS.
func portEightyHandler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		host := request.Host
		if name, _, splitErr := net.SplitHostPort(host); splitErr == nil {
			host = name
		}
		if strings.HasPrefix(request.URL.Path, "/.well-known/acme-challenge/") {
			writer.Header().Set("X-Paperboat-Error", "acme_behind_tunnel")
			http.Error(writer, "Paperboat serves HTTPS for this name and holds its certificate; the server behind it needs none. Serve http:// to Paperboat, or use tls internal or a DNS-01 challenge.", http.StatusNotFound)
			return
		}
		http.Redirect(writer, request, "https://"+host+request.URL.RequestURI(), http.StatusPermanentRedirect)
	})
}

// reportPublicTCPFailure is the public TCP listeners' failure hook. A visitor this node could not pass to the peer edge
// that holds the name got a 503 (forward_dispatch.go forwardFailed): one event per streak of that peer failure; a
// forward with no holder is the name not existing, no failure.
func reportPublicTCPFailure(reporter *reporting.Reporter) func(context.Context, string, error) {
	return func(ctx context.Context, phase string, cause error) {
		switch phase {
		case "public_tcp_reconcile", "public_tcp_listener", "public_tcp_stream", "tls_dispatch":
			reporter.ObserveFailure(ctx, phase, cause)
		case forward.StageDial, forward.StageOpen:
			reporter.FailStreak(ctx, "", phase, cause)
		}
	}
}

// reportInternalFailure reports a failure of the edge itself (reporting.InternalFailure: its configuration or its own
// state, answered 503) once per streak of its stage, and says whether cause was one.
func reportInternalFailure(ctx context.Context, reporter *reporting.Reporter, cause error) bool {
	var internal reporting.InternalFailure
	if !errors.As(cause, &internal) {
		return false
	}
	reporter.FailStreak(ctx, internal.Stage, "edge_internal", cause)
	return true
}
