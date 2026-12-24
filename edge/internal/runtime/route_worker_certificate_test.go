package runtime

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/edge/internal/tlscert"
)

type workerCertificateSource struct{ certificate *tls.Certificate }

func (s *workerCertificateSource) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	if s.certificate == nil {
		return nil, tlscert.ErrCertificateMissing
	}
	return s.certificate, nil
}
func TestRouteWorkerWaitsForManagedCertificate(t *testing.T) {
	public, thumb := durableWorkerIdentity(t)
	assignment := durableWorkerAssignment(public, thumb, "route_tls", "assignment_tls", route.TunnelHTTPSWSS)
	assignment.MatchType = route.MatchManagedExact
	assignment.PublicHost, assignment.MatchHostname = "test.tunnels.example.test", "test.tunnels.example.test"
	source := &workerCertificateSource{}
	probes := 0
	worker := &RouteWorker{Certificates: source, Ready: func(context.Context, []route.RouteRule) error { probes++; return nil }}
	if err := worker.probeCanonicalGroup(context.Background(), []control.RouteAssignment{assignment}); err == nil {
		t.Fatal("managed route ready before TLS certificate activation")
	}
	if probes != 0 {
		t.Fatal("carrier probed before certificate ready")
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"*.tunnels.example.test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	source.certificate = &tls.Certificate{Certificate: [][]byte{der}}
	if err := worker.probeCanonicalGroup(context.Background(), []control.RouteAssignment{assignment}); err != nil {
		t.Fatal(err)
	}
	if probes != 1 {
		t.Fatalf("carrier probes=%d", probes)
	}
	assignment.MatchHostname = "test.other.example"
	if err := worker.probeCanonicalGroup(context.Background(), []control.RouteAssignment{assignment}); err == nil {
		t.Fatal("wrong certificate authorized readiness")
	}
	assignment.MatchType = route.MatchExact
	source.certificate = nil
	if err := worker.probeCanonicalGroup(context.Background(), []control.RouteAssignment{assignment}); err != nil {
		t.Fatalf("custom on-demand route changed: %v", err)
	}
}

// A route whose certificate is still on its way must not end the start: a replacement edge takes no certificate steps before
// it has taken over, so ending there would make the update fail. The route serves as soon as the certificate is here.
func TestRouteWorkerStartsWithoutACertificateThatIsOnItsWay(t *testing.T) {
	public, thumb := durableWorkerIdentity(t)
	assignment := durableWorkerAssignment(public, thumb, "route_tls", "assignment_tls", route.TunnelHTTPSWSS)
	assignment.MatchType = route.MatchManagedExact
	assignment.PublicHost, assignment.MatchHostname = "test.tunnels.example.test", "test.tunnels.example.test"
	durable, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	registry, certificates := route.NewRegistry(""), &workerCertificateSource{}
	worker := &RouteWorker{
		Registry: registry, Observer: &appendRouteObserver{}, State: node.New("edge_1"), Certificates: certificates,
		Ready:  func(context.Context, []route.RouteRule) error { return nil },
		Source: &workerSnapshotSource{snapshot: control.RouteSnapshot{Routes: []control.RouteAssignment{assignment}, Complete: true, Canonical: true}},
		NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", DurableAdmissions: durable, Pulse: make(chan time.Time), DrainTimeout: time.Second,
	}
	if err := worker.Start(t.Context()); err != nil {
		t.Fatalf("start without the certificate: %v", err)
	}
	defer func() { _ = worker.Shutdown(context.Background()) }()
	if _, err := registry.Match(assignment.PublicHost, "/"); err == nil {
		t.Fatal("the route serves without its certificate")
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"*.tunnels.example.test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	certificates.certificate = &tls.Certificate{Certificate: [][]byte{der}}
	if err := worker.reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile with the certificate: %v", err)
	}
	if _, err := registry.Match(assignment.PublicHost, "/"); err != nil {
		t.Fatalf("the route does not serve with its certificate: %v", err)
	}
}

type heldPort struct{ err error }

func (p *heldPort) PrepareTCPRoutes(context.Context, []route.RouteRule) error { return p.err }

// The only tunnel of an edge waits for its certificate, or for a port another program holds: the edge starts and stays ready.
// The server gives a node that is not ready no certificate, so the tunnel would wait for ever. It serves once it can.
func TestAnEdgeIsReadyWhileItsOnlyTunnelWaits(t *testing.T) {
	public, thumb := durableWorkerIdentity(t)
	web := durableWorkerAssignment(public, thumb, "route_wait", "assignment_wait", route.TunnelHTTPSWSS)
	web.MatchType = route.MatchManagedExact
	web.PublicHost, web.MatchHostname = "test.tunnels.example.test", "test.tunnels.example.test"
	port := durableWorkerAssignment(public, thumb, "route_wait", "assignment_wait", route.TunnelTCP)
	port.Protocol, port.OriginScheme, port.PathPrefix, port.MatchType = "tcp", "tcp", "", route.MatchManagedExact
	port.PublicTCPListenerID, port.PublicTCPPort = "listener_wait", 10000
	for name, assignment := range map[string]control.RouteAssignment{"certificate": web, "port": port} {
		t.Run(name, func(t *testing.T) {
			durable, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
			if err != nil {
				t.Fatal(err)
			}
			state := node.New("edge_1")
			state.MarkReady()
			binder := &heldPort{err: errors.New("address already in use")}
			source := &workerSnapshotSource{snapshot: control.RouteSnapshot{Routes: []control.RouteAssignment{assignment}, Complete: true, Canonical: true}}
			observer := &appendRouteObserver{}
			worker := &RouteWorker{
				Registry: route.NewRegistry(""), Observer: observer, State: state, Certificates: &workerCertificateSource{},
				Ready: func(context.Context, []route.RouteRule) error { return nil }, Carrier: &workerCarrierProbe{}, PublicTCP: binder, Source: source,
				NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", DurableAdmissions: durable, Pulse: make(chan time.Time), DrainTimeout: time.Second,
			}
			pass := func(ready bool) error {
				t.Helper()
				err := worker.reconcile(t.Context())
				worker.recordReconcile(t.Context(), err)
				if state.Snapshot().Ready != ready {
					t.Fatalf("ready = %t, want %t: %v", !ready, ready, err)
				}
				return err
			}
			if err := worker.Start(t.Context()); err != nil {
				t.Fatalf("the edge does not start: %v", err)
			}
			defer func() { _ = worker.Shutdown(context.Background()) }()
			if err := pass(true); err == nil || len(observer.observations) != 0 {
				t.Fatalf("a tunnel that waits: %v, reported %v; want its reason and no report", err, observer.observations)
			}
			source.err = errors.New("another failure")
			_ = pass(false)
			source.err = nil
			_ = pass(true)
			binder.err, worker.Certificates = nil, nil
			if err := pass(true); err != nil || len(observer.observations) == 0 {
				t.Fatalf("the tunnel can be served: %v, reported %v", err, observer.observations)
			}
		})
	}
	both := errors.Join(routesWaiting{errors.New("port")}, control.ErrControlUnavailable)
	if !transientControlUnavailable(both) || transientControlUnavailable(errors.Join(both, errors.New("another"))) {
		t.Error("only a waiting tunnel and an unavailable control server are no fault of the node")
	}
}

// The new address of a tunnel being moved rides along as a domain binding next to the primary managed name: the
// route is not ready on an edge that cannot serve TLS for it, while a customer's own domain binding is not gated.
func TestRouteWorkerWaitsForTheCertificateOfAMovedAddress(t *testing.T) {
	public, thumb := durableWorkerIdentity(t)
	assignment := durableWorkerAssignment(public, thumb, "route_move", "assignment_move", route.TunnelHTTPSWSS)
	assignment.MatchType = route.MatchManagedExact
	assignment.PublicHost, assignment.MatchHostname = "old.tunnels.example.test", "old.tunnels.example.test"
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"*.tunnels.example.test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	source := &workerCertificateSource{certificate: &tls.Certificate{Certificate: [][]byte{der}}}
	worker := &RouteWorker{Certificates: source, Ready: func(context.Context, []route.RouteRule) error { return nil }}
	moved := func(host string) error {
		assignment.DomainBindings = []control.DomainBinding{{ID: "mvbinding", Hostname: host, MatchType: route.MatchExact, Generation: 2}}
		return worker.probeCanonicalGroup(context.Background(), []control.RouteAssignment{assignment})
	}
	if err := moved("new.tunnels.example.test"); err != nil {
		t.Fatalf("moved address covered by the wildcard: %v", err)
	}
	// A wildcard that does not cover the moved name (here: another parent domain) is a customer domain, not gated.
	if err := moved("app.customer.example"); err != nil {
		t.Fatalf("customer domain binding gated on the platform certificate: %v", err)
	}
	// Without the certificate the primary name already fails; a one-name coverage certificate for the primary only
	// must not authorize the moved name.
	cert = &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{"old.tunnels.example.test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	der, err = x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	source.certificate = &tls.Certificate{Certificate: [][]byte{der}}
	if err := moved("new.tunnels.example.test"); err == nil {
		t.Fatal("a certificate that does not cover the moved address authorized readiness")
	}
}
