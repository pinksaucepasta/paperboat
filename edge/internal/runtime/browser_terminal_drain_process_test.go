package runtime

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
	"github.com/pinksaucepasta/paperboat/shared/terminalend"
)

// TestBrowserTerminalDrainAcrossUpdates runs a machine update's browser terminal drain across real
// processes: this edge, wired as cmd/paperboat-edge wires it, and the machine (cli internal/browserterminal
// TestBrowserTerminalDrainMachine: one PTY session, three worker generations, the console's terminal
// client). The browser sees no close and no pause through two handovers, then exactly one 4301 reattach at
// the drain cap with no output lost or repeated.
//
// CI builds the machine test binary and sets PAPERBOAT_DRAIN_MACHINE_TEST_BINARY (tools/ci-job.sh edge).
func TestBrowserTerminalDrainAcrossUpdates(t *testing.T) {
	binary := os.Getenv("PAPERBOAT_DRAIN_MACHINE_TEST_BINARY")
	if binary == "" {
		t.Skip("needs the machine test binary: cd cli && go test -c -o drain-machine.test ./internal/browserterminal")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	dir := t.TempDir()
	describe, policy := startDrainEdge(t, ctx, dir, &drainTickets{path: filepath.Join(dir, "tickets.json")}, nil)
	browsers := httptest.NewServer(policy)
	defer browsers.Close()
	describe["browser_url"] = "ws" + strings.TrimPrefix(browsers.URL, "http") + "/v1/browser-terminal"
	writeDrainEdge(t, dir, describe)
	var output bytes.Buffer
	machine := exec.CommandContext(ctx, binary, "-test.run=^TestBrowserTerminalDrainMachine$", "-test.count=1", "-test.v")
	machine.Env = append(os.Environ(), "PAPERBOAT_DRAIN_DIR="+dir)
	machine.Stdout, machine.Stderr = &output, &output
	if err := machine.Run(); err != nil {
		t.Fatalf("machine side failed: %v\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "--- PASS: TestBrowserTerminalDrainMachine") {
		t.Fatalf("the machine side did not run its check:\n%s", output.String())
	}
	t.Log(lastLines(output.String(), 12))
}

// TestPBJoinsASharedTerminalThroughTheEdge runs pb's client for a terminal shared by email or with a code against this
// edge and a real machine (cli internal/browserterminal TestPBJoinsASharedTerminalMachine).
func TestPBJoinsASharedTerminalThroughTheEdge(t *testing.T) {
	binary := os.Getenv("PAPERBOAT_DRAIN_MACHINE_TEST_BINARY")
	if binary == "" {
		t.Skip("needs the machine test binary: cd cli && go test -c -o drain-machine.test ./internal/browserterminal")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	dir := t.TempDir()
	describe, policy := startDrainEdge(t, ctx, dir, &endedTickets{drainTickets{path: filepath.Join(dir, "tickets.json")}}, nil)
	browsers := httptest.NewTLSServer(policy)
	defer browsers.Close()
	describe["browser_url"] = "wss://" + describe["edge_host"] + "/v1/browser-terminal"
	describe["address"] = browsers.Listener.Addr().String()
	writeDrainEdge(t, dir, describe)
	var output bytes.Buffer
	machine := exec.CommandContext(ctx, binary, "-test.run=^TestPBJoinsASharedTerminalMachine$", "-test.count=1", "-test.v")
	machine.Env = append(os.Environ(), "PAPERBOAT_DRAIN_DIR="+dir)
	machine.Stdout, machine.Stderr = &output, &output
	if err := machine.Run(); err != nil {
		t.Fatalf("machine side failed: %v\n%s", err, output.String())
	}
	if !strings.Contains(output.String(), "--- PASS: TestPBJoinsASharedTerminalMachine") {
		t.Fatalf("the machine side did not run its check:\n%s", output.String())
	}
}

// endedTickets ends an admission as the control plane does, once the machine side writes <tickets>.revoked.
type endedTickets struct{ drainTickets }

func (e *endedTickets) Admit(ctx context.Context, ticket, origin, host string) (control.BrowserTerminalAdmission, error) {
	admission, err := e.drainTickets.Admit(ctx, ticket, origin, host)
	if err != nil {
		return admission, err
	}
	closed, stop := make(chan struct{}), make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				if _, err := os.Stat(e.path + ".revoked"); err == nil {
					close(closed)
					return
				}
			}
		}
	}()
	admission.Closed, admission.Close = closed, sync.OnceFunc(func() { close(stop) })
	admission.EndReason = func() terminalend.Reason {
		select {
		case <-closed:
			return terminalend.Revoked
		default:
			return ""
		}
	}
	return admission, nil
}

type drainAdmitter interface {
	Admit(ctx context.Context, ticket, origin, host string) (control.BrowserTerminalAdmission, error)
}

// startDrainEdge starts this edge with admissions from dir; it returns what the machine must know of it and its public handler.
func startDrainEdge(t *testing.T, ctx context.Context, dir string, tickets drainAdmitter, throttles *edgehttp.Throttles) (map[string]string, http.Handler) {
	t.Helper()
	const node, epoch, runtimeHost = "edge_drain", "edge_epoch_drain_1", "machine.runtime.example.test"
	trust, err := newTestProcessCarrierServerTrust(node, epoch, "127.0.0.1", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: node, ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := edgehttp.NewRuntimeRouteRegistry(edgehttp.RuntimeRouteRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	hub := edgehttp.NewBrowserTerminalHub()
	worker := &RuntimeCarrierWorker{Source: drainSource{path: filepath.Join(dir, "admissions.json")}, Expected: expected, Routes: routes, BrowserTerminalHub: hub, Interval: 50 * time.Millisecond, Timeout: time.Second}
	if err := worker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Shutdown(context.Background()) })

	// The carrier listener as cmd/paperboat-edge's carrier component builds it.
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{trust.Certificate}, ClientAuth: tls.RequireAnyClientCert,
		VerifyConnection: func(state tls.ConnectionState) error { _, err := expected.PeerBinding(state); return err }}
	carrierConfig := datacarrier.DefaultConfig()
	carrierConfig.MaximumStreams = 256
	carrierConfig.Authorize = expected
	endpoint := datacarrier.EndpointConfig{Address: "127.0.0.1:0", TLS: tlsConfig, PeerBinding: expected.PeerBinding}
	quic := endpoint
	service, err := datacarrier.NewHTTPService(ctx, datacarrier.ServiceConfig{Carrier: carrierConfig, TCP: &endpoint, QUIC: &quic})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	go func() {
		for {
			server, err := service.Accept(ctx)
			if err != nil {
				return
			}
			go func() { _ = worker.Handle(ctx, server) }()
		}
	}()

	transport, err := edgehttp.NewRuntimeRouteTransport(edgehttp.RuntimeRouteTransportConfig{Registry: routes, StreamOpenTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := edgehttp.New(edgehttp.Config{
		TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 8192, MaxBodyBytes: 8192, Routes: edgehttp.NewRuntimeRouteMatcher(routes),
		RuntimeCarrierTransport: transport, BrowserTerminalHub: hub, BrowserTerminal: tickets, Throttles: throttles,
		OnFailure: func(_ context.Context, err error) { t.Logf("edge reported: %v", err) },
	}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"node_id": node, "epoch": epoch, "h2": "h2://" + service.TCPAddr().String(), "h3": "h3://" + service.QUICAddr().String(),
		"spki": trust.SPKISHA256, "chain": trust.CertificateChainPEM, "edge_host": runtimeHost, "runtime_host": runtimeHost}, policy
}

func writeDrainEdge(t *testing.T, dir string, describe map[string]string) {
	t.Helper()
	raw, err := json.Marshal(describe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "edge.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// drainSource is the control plane's runtime carrier admissions for this edge: whatever the machine wrote last.
type drainSource struct{ path string }

func (s drainSource) RuntimeCarrierAdmissions(context.Context, string, string, string) (control.AdmissionUpdate, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return control.AdmissionUpdate{Complete: true}, nil
	}
	if err != nil {
		return control.AdmissionUpdate{}, err
	}
	var admissions []runtimewire.Admission
	if err := json.Unmarshal(raw, &admissions); err != nil {
		return control.AdmissionUpdate{}, err
	}
	// The machine waits for this file instead of sleeping for the pull interval: it names the generation read last.
	if len(admissions) != 0 {
		ack := strconv.FormatUint(admissions[0].AttachmentGeneration, 10)
		if err := os.WriteFile(s.path+".pulled.tmp", []byte(ack), 0o600); err == nil {
			_ = os.Rename(s.path+".pulled.tmp", s.path+".pulled")
		}
	}
	return control.AdmissionUpdate{Complete: true, Admissions: admissions}, nil
}
func (drainSource) TunnelChanges(ctx context.Context, _, _, _ string, _ time.Duration) (runtimewire.TunnelChanges, error) {
	<-ctx.Done()
	return runtimewire.TunnelChanges{}, ctx.Err()
}
func (drainSource) ObserveRuntimeCarriers(context.Context, string, string, []runtimewire.Observation) ([]string, error) {
	return nil, nil
}

// drainTickets admits each browser connection with the next credential the machine minted for it.
type drainTickets struct {
	path string
	mu   sync.Mutex
	used int
}

func (d *drainTickets) Admit(context.Context, string, string, string) (control.BrowserTerminalAdmission, error) {
	raw, err := os.ReadFile(d.path)
	if err != nil {
		return control.BrowserTerminalAdmission{}, err
	}
	var tickets []struct {
		Credential        string `json:"credential"`
		TerminalSessionID string `json:"terminal_session_id"`
		AttachmentID      string `json:"attachment_id"`
	}
	if err := json.Unmarshal(raw, &tickets); err != nil {
		return control.BrowserTerminalAdmission{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.used >= len(tickets) {
		return control.BrowserTerminalAdmission{}, fmt.Errorf("browser connection %d has no ticket", d.used+1)
	}
	ticket := tickets[d.used]
	d.used++
	return control.BrowserTerminalAdmission{Credential: ticket.Credential, TerminalSessionID: ticket.TerminalSessionID, AttachmentID: ticket.AttachmentID,
		Closed: make(chan struct{}), Close: func() {}}, nil
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
