// paperboat-relay runs private DERP/QUIC and DERP/WSS roles. It has no public HTTP ingress.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/relay/nodelifecycle"
	"github.com/pinksaucepasta/paperboat/relay/peerrelay"
	_ "github.com/pinksaucepasta/paperboat/relay/reportcause"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/jwks"
	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"go4.org/mem"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=stun-server-and-disco-keys
	"tailscale.com/net/stunserver"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=stun-server-and-disco-keys
	"tailscale.com/types/key"
)

var version = "development"

// commit is the 40-hex source commit, set by the image build; empty in a local build.
var commit string

func versionLine() string {
	if commit == "" {
		return "paperboat-relay " + version
	}
	return "paperboat-relay " + version + " (revision " + commit + ")"
}

func runContext(processCtx context.Context, reporters ...*reporting.Reporter) error {
	var reporter *reporting.Reporter
	if len(reporters) > 0 {
		reporter = reporters[0]
	}
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Fprintln(os.Stdout, versionLine())
		return nil
	}
	if generated, handled, err := selfhost.RuntimeArgs(os.Args[1:]); handled {
		if err != nil {
			return err
		}
		os.Args = append([]string{os.Args[0]}, generated...)
	}
	fs := flag.NewFlagSet("paperboat-relay", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	listen := fs.String("listen", "", "UDP listen address")
	wssListen := fs.String("wss-listen", "", "WSS/TCP listen address")
	tunnelListen := fs.String("tunnel-listen", "", fmt.Sprintf("loopback carrier-tunnel input from the co-located edge (127.0.0.1:%d); empty: none", edgeports.RelayTunnel))
	cert := fs.String("tls-cert", "", "TLS certificate file")
	private := fs.String("tls-key", "", "TLS private key file")
	keys := fs.String("jwks", "", "trusted Paperboat issuer JWKS file")
	issuer := fs.String("issuer", "", "Paperboat issuer")
	node := fs.String("node-id", "", "registered relay node ID")
	generation := fs.Uint64("node-generation", 0, "registered node generation")
	controlURL := fs.String("control-url", "", "authenticated control-plane HTTPS base URL")
	controlCA := fs.String("control-ca", "", "optional control-plane CA bundle")
	controlCredential := fs.String("control-credential-file", "", "control-plane credential file")
	nodeState := fs.String("node-state", "", "durable node startup state file")
	servicePath := fs.String("peer-relay-service", "", "registered public service descriptor JSON file")
	serviceKeyPath := fs.String("peer-relay-disco-key", "", "private service discovery key file (rawurl base64)")
	serviceAddresses := fs.String("peer-relay-addresses", "", fmt.Sprintf("comma-separated advertised UDP relay IP:port addresses (mesh port %d by convention)", edgeports.RelayMesh))
	healthAddress := fs.String("health-address", "", fmt.Sprintf("private loopback health listener (/readyz, /metrics); a node whose deployment requires reporting uses 127.0.0.1:%d", edgeports.RelayHealth))
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stdout)
			fs.PrintDefaults()
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected relay arguments")
	}
	if *nodeState != "" {
		// The error limits survive a restart beside the relay's durable state, so a crash loop gets no fresh allowance.
		reporter.PersistFloodState(filepath.Join(filepath.Dir(*nodeState), reporting.FloodStateFile))
	}
	if *listen == "" || *wssListen == "" || *keys == "" {
		return errors.New("DERP/QUIC and WSS listen addresses and trusted JWKS are required")
	}
	_, quicPort, quicAddressErr := net.SplitHostPort(*listen)
	_, wssPort, wssAddressErr := net.SplitHostPort(*wssListen)
	quicPortNumber, quicPortErr := strconv.Atoi(quicPort)
	wssPortNumber, wssPortErr := strconv.Atoi(wssPort)
	if quicAddressErr != nil || wssAddressErr != nil || quicPortErr != nil || wssPortErr != nil || quicPortNumber < 1 || quicPortNumber > 65535 || wssPortNumber < 1 || wssPortNumber > 65535 || quicPortNumber == wssPortNumber {
		return errors.New("DERP/QUIC and WSS/STUN listen ports must be valid and distinct")
	}
	if *tunnelListen != "" {
		if a, e := netip.ParseAddrPort(*tunnelListen); e != nil || !a.Addr().IsLoopback() || a.Port() == 0 {
			return errors.New("the carrier-tunnel listen address must be a loopback IP:port")
		}
	}
	pair, err := tls.LoadX509KeyPair(*cert, *private)
	if err != nil {
		return serviceFailure{error: err, definition: "service_build"}
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return serviceFailure{error: err, definition: "service_build"}
	}
	raw, err := os.ReadFile(*keys)
	if err != nil {
		return serviceFailure{error: err, definition: "service_build"}
	}
	trust := &jwks.Trust{}
	trusted, err := trust.Apply(raw)
	if err != nil {
		return err
	}
	credentialInfo, err := os.Stat(*controlCredential)
	if err != nil {
		return serviceFailure{error: err, definition: "service_build"}
	}
	if credentialInfo.Size() > 4096 || credentialInfo.Mode().Perm()&0077 != 0 {
		return errors.New("cannot read private control credential file")
	}
	credential, err := os.ReadFile(*controlCredential)
	if err != nil {
		return serviceFailure{error: err, definition: "service_build"}
	}
	var controlHTTP *http.Client
	if *controlCA != "" {
		raw, e := os.ReadFile(*controlCA)
		if e != nil {
			return serviceFailure{error: e, definition: "service_build"}
		}
		roots, e := x509.SystemCertPool()
		if e != nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM(raw) {
			return errors.New("control CA contains no certificates")
		}
		controlHTTP = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}}
	}
	var controlTrace func(context.Context, string) (string, string, func(string, string))
	if reporter != nil {
		controlTrace = reporter.ControlTrace
	}
	control, err := nodelifecycle.New(nodelifecycle.Config{URL: *controlURL, Credential: strings.TrimSpace(string(credential)), NodeID: *node, Version: version, Trust: trust, ServingSPKISHA256: nodemesh.SPKIPin(leaf), ExpectedGeneration: *generation, StatePath: *nodeState, HTTP: controlHTTP, ControlTrace: controlTrace, ControlFailure: func(ctx context.Context, reference string, err error) {
		reporter.ControlFailure(ctx, "relay_control", reference, err)
	}, ControlRecovered: func() { reporter.ControlRecovered("relay_control") }, LeaseResult: func(ctx context.Context, err error) {
		reportStreak(ctx, reporter, "", "relay_lease", err)
	}})
	if err != nil {
		return err
	}
	defer control.Close()
	startup, stopStartup := context.WithTimeout(processCtx, 5*time.Second)
	lease, err := control.Start(startup)
	stopStartup()
	if err != nil {
		return serviceFailure{error: err, definition: "service_start"}
	}
	if keys := control.StartKeys(); keys != nil {
		trusted = keys
	}
	server, err := derpquic.NewServer(derpquic.Verifier{Issuer: *issuer, NodeID: *node, NodeGeneration: lease.Generation, ProcessEpoch: lease.ProcessEpoch, Keys: trusted})
	if err != nil {
		return err
	}
	mesh, err := derpquic.NewMesh(derpquic.MeshConfig{Cert: pair, LinkResult: func(peer string, err error) {
		reportStreak(processCtx, reporter, peer, "relay_mesh", err)
	}})
	if err != nil {
		return serviceFailure{error: err, definition: "service_build"}
	}
	if err = server.SetMesh(mesh); err != nil {
		return err
	}
	server.SetKeyRefresher(func() error {
		refresh, stop := context.WithTimeout(context.WithoutCancel(processCtx), 5*time.Second)
		defer stop()
		return control.Observe(refresh, server, false)
	})
	var peerService *peerrelay.Server
	if *servicePath != "" || *serviceKeyPath != "" || *serviceAddresses != "" {
		if *servicePath == "" || *serviceKeyPath == "" || *serviceAddresses == "" {
			return errors.New("peer relay requires its registered descriptor, discovery key and UDP addresses")
		}
		raw, e := os.ReadFile(*servicePath)
		if e != nil {
			return serviceFailure{error: e, definition: "service_build"}
		}
		if len(raw) > 4096 {
			return errors.New("cannot read peer relay descriptor")
		}
		var descriptor derpquic.ServiceDescriptor
		if json.Unmarshal(raw, &descriptor) != nil || !descriptor.Valid() {
			return errors.New("invalid peer relay descriptor")
		}
		encoded, e := os.ReadFile(*serviceKeyPath)
		if e != nil {
			return serviceFailure{error: e, definition: "service_build"}
		}
		if len(encoded) > 128 {
			return errors.New("cannot read peer relay discovery key")
		}
		private, e := base64url.Decode(strings.TrimSpace(string(encoded)))
		if e != nil || len(private) != 32 || private[0]&7 != 0 || private[31]&128 != 0 || private[31]&64 == 0 {
			return errors.New("invalid peer relay discovery key")
		}
		var addresses []netip.AddrPort
		for _, value := range strings.Split(*serviceAddresses, ",") {
			a, e := netip.ParseAddrPort(value)
			if e != nil {
				return errors.New("invalid peer relay UDP address")
			}
			addresses = append(addresses, a)
		}
		relay, e := peerrelay.New(peerrelay.Config{Service: descriptor, DiscoPrivate: key.DiscoPrivateFromRaw32(mem.B(private)), Port: addresses[0].Port(), Addresses: addresses})
		if e != nil {
			return e
		}
		defer relay.Close()
		peerService = relay
		if e = server.SetControlService(descriptor, relay.Handle); e != nil {
			return e
		}
	}
	if !server.MatchesControlService(lease.PeerRelay) {
		return errors.New("configured peer relay service does not match registered node")
	}
	socket, err := net.ListenPacket("udp", *listen)
	if err != nil {
		return serviceFailure{error: fmt.Errorf("bind relay UDP listener: %w", err), definition: "service_start"}
	}
	defer socket.Close()
	tcp, err := net.Listen("tcp", *wssListen)
	if err != nil {
		return serviceFailure{error: fmt.Errorf("bind relay WSS listener: %w", err), definition: "service_start"}
	}
	defer tcp.Close()
	var tunnel net.Listener
	if *tunnelListen != "" {
		if tunnel, err = net.Listen("tcp", *tunnelListen); err != nil {
			return serviceFailure{error: fmt.Errorf("bind relay carrier-tunnel listener: %w", err), definition: "service_start"}
		}
		defer tunnel.Close()
	}
	wssTLS := derpquic.WSSServerTLS(pair)
	// Every machine's relay latency probe is a TCP connect and close (cli/internal/netlatency), which net/http logged as
	// "TLS handshake error ... EOF": about 10,000 lines per relay per two hours on 12-17.
	httpServer := &http.Server{Handler: httpaccess.Wrap(httpaccess.Options{Server: "relay_wss", Report: reporter.HTTPFailure}, versionHandler(server.WSSHandler())), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16 << 10,
		ErrorLog: log.New(httpaccess.ServerLogFilter(log.Printf), "", 0)}
	ctx, cancel := context.WithCancel(processCtx)
	defer cancel()
	// The operator-approved WSS TCP port also serves STUN over UDP. This
	// separate socket lets magicsock discover public endpoints without making
	// QUIC packet handling depend on unauthenticated STUN traffic.
	stun := stunserver.New(ctx)
	if err := stun.Listen(*wssListen); err != nil {
		return serviceFailure{error: fmt.Errorf("bind relay STUN listener: %w", err), definition: "service_start"}
	}
	var metricsDone chan struct{}
	if reporter != nil {
		metricsDone = make(chan struct{})
		go func() {
			defer safego.Report()
			defer close(metricsDone)
			ticker := time.NewTicker(reporting.SnapshotInterval)
			defer ticker.Stop()
			previous := server.Snapshot()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					current := server.Snapshot()
					reporter.ExportDrops(ctx)
					snapshots := []reporting.Snapshot{{Name: "paperboat_relay_sessions", Kind: "gauge", Value: float64(current.Connections)}, {Name: "paperboat_relay_admissions_total", Kind: "counter", Value: float64(current.Accepted), Labels: map[string]string{"outcome": "success"}}, {Name: "paperboat_relay_admissions_total", Kind: "counter", Value: float64(current.Denied), Labels: map[string]string{"outcome": "rejected"}}, {Name: "paperboat_relay_packets_total", Kind: "counter", Value: float64(current.Forwarded), Labels: map[string]string{"outcome": "forwarded"}}, {Name: "paperboat_relay_packets_total", Kind: "counter", Value: float64(current.Dropped), Labels: map[string]string{"outcome": "dropped"}}}
					for i, reason := range derpquic.RefusalReasonNames {
						snapshots = append(snapshots, reporting.Snapshot{Name: "paperboat_relay_refusals_total", Kind: "counter", Value: float64(current.DeniedBy[i]), Labels: map[string]string{"reason": reason}})
					}
					for i, reason := range derpquic.DropReasonNames {
						snapshots = append(snapshots, reporting.Snapshot{Name: "paperboat_relay_drops_total", Kind: "counter", Value: float64(current.DroppedBy[i]), Labels: map[string]string{"reason": reason}})
					}
					if peerService != nil {
						peer := peerService.Snapshot()
						snapshots = append(snapshots, reporting.Snapshot{Name: "paperboat_peer_relay_allocations", Kind: "gauge", Value: float64(peer.Allocations)}, reporting.Snapshot{Name: "paperboat_peer_relay_admissions_total", Kind: "counter", Value: float64(peer.Admitted), Labels: map[string]string{"outcome": "success"}}, reporting.Snapshot{Name: "paperboat_peer_relay_admissions_total", Kind: "counter", Value: float64(peer.Denied), Labels: map[string]string{"outcome": "rejected"}}, reporting.Snapshot{Name: "paperboat_peer_relay_packets_total", Kind: "counter", Value: float64(peer.AuthorizedPackets)})
					}
					reporter.MetricSnapshots(ctx, snapshots)
					if current.Denied > previous.Denied {
						reporter.Observe(ctx, "relay_admission", "rejected", "unauthorized", "", 0)
					}
					if current.Accepted > previous.Accepted {
						reporter.Observe(ctx, "relay_session", "success", "ok", "", 0)
					}
					if current.Dropped > previous.Dropped {
						reporter.Observe(ctx, "relay_session", "failed", "capacity", "", 0)
					}
					previous = current
				}
			}
		}()
		defer func() { cancel(); <-metricsDone }()
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	stopped := make(chan struct{})
	defer func() { cancel(); <-stopped }()
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			return
		case <-signals:
			// Process shutdown (pbh swaps the image with docker stop): report draining, then end every carrier.
			server.DrainAnnounced(ctx, func(ctx context.Context) error { return control.Observe(ctx, server, true) })
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-ctx.Done():
			case <-timer.C:
				cancel()
			}
		}
	}()
	if lease.Draining {
		// The operator drained this node: apply the start lease's drain before the first accept, so a restart inside the
		// drain admits no client at all (not only after its first heartbeat).
		if err = server.DrainBeforeServe(nodelifecycle.DrainDeadline(lease)); err != nil {
			return serviceFailure{error: err, definition: "service_build"}
		}
	}
	errs := make(chan error, 5)
	go func() {
		defer safego.Report()
		errs <- server.Serve(ctx, socket, &tls.Config{Certificates: []tls.Certificate{pair}})
	}()
	go func() { defer safego.Report(); errs <- httpServer.Serve(tls.NewListener(tcp, wssTLS)) }()
	if tunnel != nil {
		// The same WSS service behind the edge's HTTPS tunnel: same TLS, same handler, the client's real address.
		go func() {
			defer safego.Report()
			errs <- httpServer.Serve(tls.NewListener(derpquic.NewTunnelListener(tunnel), wssTLS))
		}()
	}
	go func() { defer safego.Report(); errs <- stun.Serve() }()
	controlDone := make(chan struct{})
	go func() { defer safego.Report(); defer close(controlDone); errs <- control.Run(ctx, server) }()
	go reporter.LogUnconfigured(ctx, slog.New(slog.NewJSONHandler(os.Stderr, nil)), "paperboat-relay", reporting.UnconfiguredLogInterval)
	stopHealth := serveHealth(*healthAddress, reporter.Enabled(), reporting.Required(), server.Ready, slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	defer stopHealth()
	failureDefinition := "service_run"
	started := server.Ready
	if lease.Draining {
		started = server.Serving // drained from the start: it serves no client, so it never turns ready
	}
	err = waitReady(ctx, started, errs)
	if err != nil {
		failureDefinition = "service_start"
	}
	if err == nil {
		serviceEvent(ctx, reporter, "ready", 0)
		err = <-errs
	}
	wasCanceled := ctx.Err() != nil
	cancel()
	<-controlDone
	server.Drain(time.Now())
	observe, stopObserve := context.WithTimeout(context.WithoutCancel(processCtx), time.Second)
	_ = control.Observe(observe, server, true)
	stopObserve()
	server.Close()
	shutdown, stopShutdown := context.WithTimeout(context.WithoutCancel(processCtx), 5*time.Second)
	_ = httpServer.Shutdown(shutdown)
	stopShutdown()
	server.Wait()
	if wasCanceled || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return serviceFailure{error: err, definition: failureDefinition}
}

type serviceFailure struct {
	error
	definition string
}

func (e serviceFailure) Unwrap() error { return e.error }

func main() {
	reporter, err := reporting.NewOrDisabled("paperboat-relay")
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
	code := executeContext(ctx, reporter)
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
			fmt.Fprintf(os.Stderr, "paperboat-relay stopped after an internal process panic; support reference %s\n", fault.CorrelationID)
		}
	}, reporter.CloseContext)
}

func executeContext(ctx context.Context, reporter *reporting.Reporter) (code int) {
	started := time.Now()
	defer func() {
		if recovered := recover(); recovered != nil {
			fault := reporter.CaptureFailure(ctx, "process_panic", reporting.PanicFailure{})
			if fault.CorrelationID != "" {
				fmt.Fprintf(os.Stderr, "paperboat-relay stopped during %s (%s); support reference %s\n", fault.Stage, fault.Cause, fault.CorrelationID)
			}
			code = 2
		}
	}()
	if err := runContext(ctx, reporter); err != nil {
		failure := serviceFailure{error: err, definition: "service_config"}
		var knownFailure serviceFailure
		if errors.As(err, &knownFailure) {
			failure = knownFailure
			if failure.definition == "" {
				failure.definition = "service_run"
			}
		}
		fault := reporter.CaptureFailure(ctx, failure.definition, failure.error)
		if fault.CorrelationID != "" {
			fmt.Fprintf(os.Stderr, "paperboat-relay stopped during %s (%s); support reference %s\n", fault.Stage, fault.Cause, fault.CorrelationID)
		} else {
			fmt.Fprintf(os.Stderr, "paperboat-relay stopped during %s (%s); support reference unavailable\n", failureStage(failure.definition), reporting.SafeFailureCause(failure.error))
		}
		return 1
	}
	if len(os.Args) != 2 || os.Args[1] != "version" && os.Args[1] != "--version" {
		serviceEvent(ctx, reporter, "shutdown", time.Since(started))
	}
	return 0
}

func failureStage(definition string) string {
	switch definition {
	case "service_config", "service_build":
		return "configure"
	case "service_start":
		return "startup"
	case "service_run":
		return "serve"
	default:
		return "unknown"
	}
}

// SDK drain is local completion of export attempts; receipt remains unconfirmed.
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
		"schema", "paperboat.edge_event.v1", "at", time.Now().UTC(), "severity", severity, "name", "reporting_shutdown", "outcome", "state_change", "component", "paperboat-relay",
		"operation", "service_lifecycle", "stage", "shutdown", "code", "telemetry_shutdown",
		"support_reference", reference, "correlation_id", reference,
		"flush_status", reporter.FlushStatus(), "sdk_http_failures", reporter.SDKHTTPFailures(), "sdk_http_refused", reporter.ExportRefusal(),
		"sdk_submissions_dropped", reporter.SDKSubmissionsDropped(), "delivery", "unconfirmed")
}

// serviceEvent owns the finite process lifecycle fields and their common reference.
func serviceEvent(ctx context.Context, reporter *reporting.Reporter, code string, duration time.Duration) {
	if code != "ready" && code != "shutdown" {
		return
	}
	reference := reporting.SupportReference(ctx)
	if reference == "" {
		reference = reporting.Reference()
	}
	logging.JSON(os.Stderr).InfoContext(ctx, "relay_service_lifecycle",
		"schema", "paperboat.edge_event.v1", "at", time.Now().UTC(), "severity", "info",
		"component", "paperboat-relay", "operation", "service_lifecycle", "stage", "serve",
		"name", "relay_service_lifecycle", "code", code, "outcome", "success",
		"support_reference", reference, "correlation_id", reference)
	reporter.Observe(ctx, "service_lifecycle", "success", code, reference, duration)
}

func waitReady(ctx context.Context, ready func() bool, failures <-chan error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-failures:
			return err
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if ready() {
			return nil
		}
		select {
		case err := <-failures:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// reportStreak reports a repeating failure of key once per streak; nil ends the streak.
func reportStreak(ctx context.Context, reporter *reporting.Reporter, key, definition string, err error) {
	if err == nil {
		reporter.RecoverStreak(key, definition)
		return
	}
	reporter.FailStreak(ctx, key, definition, err)
}
