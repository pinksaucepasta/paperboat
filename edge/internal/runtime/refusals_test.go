package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/shared/tlscertwire"
)

func recordFaults(t *testing.T) (*reporting.Reporter, *[]reporting.Fault) {
	t.Helper()
	faults := &[]reporting.Fault{}
	reporter, _, err := reporting.NewRecordingReporter("paperboat-edge", func(f reporting.Fault) { *faults = append(*faults, f) })
	if err != nil {
		t.Fatal(err)
	}
	return reporter, faults
}

// One bad entry in the list of private connections costs only itself and is reported once. When every entry is bad, the
// fault is this node's (its clock, its carrier certificate): it keeps what it holds.
func TestOneBadPrivateConnectionCostsOnlyItself(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	trust, err := newTestProcessCarrierServerTrust("edge_1", "edge_epoch_1", "edge.example.test", time.Now().UTC(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	of := func(name string) control.PrivateAccessCarrierAdmission {
		return control.PrivateAccessCarrierAdmission{
			Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessAdmissionKind, AccountID: "account_" + name, MachineID: "machine_" + name, InstallationGeneration: 1,
			AccessorPublicKey: publicKey, AccessorThumbprint: thumbprint, ResourceKind: "tunnel", ResourceID: "tunnel_" + name, ConnectorID: "connector_" + name, TunnelName: "web", RouteName: "default",
			CarrierSessionID: "session_" + name, RouteID: "route_" + name, RouteGeneration: 1, SessionGeneration: 1, ProcessGeneration: 1, ConfigGeneration: 1, AssignmentGeneration: 1, AssignmentID: "assignment_" + name,
			ConfigContentHash: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", EdgeNodeID: "edge_1", EdgeProcessEpoch: "edge_epoch_1", Protocol: "http", Hostname: name + ".example.test", MatchType: "exact",
			EdgeEndpoints: []string{"h2://edge.example.test:7272", "h3://edge.example.test:7273"}, ExpiresAt: time.Now().Add(time.Hour), TunnelID: "tunnel_" + name, CarrierConnectorID: "connector_" + name,
			EdgeCarrierServerSPKISHA256: trust.SPKISHA256, EdgeCarrierServerCertificateChainPEM: trust.CertificateChainPEM,
		}
	}
	chain, kind := of("chain"), of("kind")
	chain.EdgeCarrierServerCertificateChainPEM, kind.Kind = "none", "none"
	twice := of("twice")
	twice.AssignmentID = "assignment_other"
	admissions, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	source := &recoveryAccessorSource{}
	reporter, faults := recordFaults(t)
	worker := &RouteWorker{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", AccessorSource: source, AccessorAdmissions: admissions, Reporter: reporter, State: node.New("edge_1"), Registry: route.NewRegistry("")}
	for _, step := range []struct {
		name   string
		list   []control.PrivateAccessCarrierAdmission
		held   []string
		faults int
		fails  bool
	}{
		{"bad entries", []control.PrivateAccessCarrierAdmission{chain, of("a"), of("twice"), kind, of("b"), twice}, []string{"route_a", "route_b"}, 1, false},
		{"the same again", []control.PrivateAccessCarrierAdmission{chain, of("a"), of("twice"), kind, of("b"), twice}, []string{"route_a", "route_b"}, 1, false},
		{"only bad ones", []control.PrivateAccessCarrierAdmission{chain, kind}, []string{"route_a", "route_b"}, 1, true},
		{"repaired", []control.PrivateAccessCarrierAdmission{of("a"), of("chain")}, []string{"route_a", "route_chain"}, 1, false},
		{"none any more", nil, nil, 1, false},
	} {
		source.admissions = step.list
		if err := worker.reconcileAccessor(t.Context()); (err != nil) != step.fails {
			t.Fatalf("%s: %v", step.name, err)
		}
		var held []string
		for _, a := range admissions.Snapshot() {
			held = append(held, a.RouteID)
		}
		if slices.Sort(held); !slices.Equal(held, step.held) || len(*faults) != step.faults {
			t.Fatalf("%s: held %v with %d reports, want %v with %d", step.name, held, len(*faults), step.held, step.faults)
		}
	}
}

// The same for the list of machine connections.
func TestOneBadMachineConnectionCostsOnlyItself(t *testing.T) {
	of := func(name string) runtimewire.Admission {
		a := runtimeAdmission(t)
		a.Binding.RouteID, a.Binding.HostID, a.Binding.SessionID, a.Hostname = "route_"+name, "host_"+name, "session_"+name, name+".runtime.example.test"
		return a
	}
	bad := of("bad")
	bad.Binding.EdgeCarrierServerCertificateChainPEM = "none"
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := edgehttp.NewRuntimeRouteRegistry(edgehttp.RuntimeRouteRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	source := &runtimeSourceFake{}
	reporter, faults := recordFaults(t)
	worker := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: routes, Reporter: reporter, Interval: time.Second, Timeout: time.Second}
	for _, step := range []struct {
		name  string
		list  []runtimewire.Admission
		held  []string
		fails bool
	}{
		{"one bad entry", []runtimewire.Admission{of("a"), bad, of("b")}, []string{"route_a", "route_b"}, false},
		{"the same again", []runtimewire.Admission{of("a"), bad, of("b")}, []string{"route_a", "route_b"}, false},
		{"only bad ones", []runtimewire.Admission{bad}, []string{"route_a", "route_b"}, true},
		{"repaired", []runtimewire.Admission{of("a"), of("bad")}, []string{"route_a", "route_bad"}, false},
	} {
		source.admissions = step.list
		if err := worker.reconcile(t.Context(), nil); (err != nil) != step.fails {
			t.Fatalf("%s: %v", step.name, err)
		}
		var held []string
		for _, a := range expected.Snapshot() {
			held = append(held, a.RouteID)
		}
		if !slices.Equal(held, step.held) {
			t.Fatalf("%s: held %v, want %v", step.name, held, step.held)
		}
		if step.name == "the same again" && len(*faults) != 1 {
			t.Fatalf("one bad entry was reported %d times", len(*faults))
		}
	}
}

// A certificate message that is not proven, and a step the edge refuses, keep no other certificate away.
func TestOneBadCertificateMessageCostsOnlyItself(t *testing.T) {
	now := time.Now().UTC()
	of := func(name string) tlscertwire.DistributionMessage {
		m := tlscertwire.DistributionMessage{Version: 1, Action: "activate", CertificateID: "certificate_" + name, AccountID: "account_1", TunnelID: "tunnel_1",
			DomainID: "domain_" + name, Hostname: name + ".example.test", DomainGeneration: 1, CertificateGeneration: 1, EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_0001",
			AssignmentGeneration: 1, Fingerprint: base64.RawURLEncoding.EncodeToString(append([]byte{1}, make([]byte, 31)...)), Issuer: "test-ca",
			NotBefore: now.Add(-time.Hour), ExpiresAt: now.Add(time.Minute), CertificateExpiresAt: now.Add(time.Hour), IssuedAt: now}
		proof, err := tlscertwire.ProofMAC(m, []byte(certificateTestCredential))
		if err != nil {
			t.Fatal(err)
		}
		m.Proof = base64.RawURLEncoding.EncodeToString(proof)
		return m
	}
	bad := of("bad")
	bad.Hostname = "changed.example.test"
	page := []tlscertwire.DistributionMessage{bad, of("a"), of("b")}
	var answered []string
	worker := certificateWorker(t, time.Hour, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == tlscertwire.PullPath {
			return certificatePage(t, page...), nil
		}
		var ack tlscertwire.DistributionAck
		err := json.NewDecoder(r.Body).Decode(&ack)
		answered = append(answered, ack.CertificateID+" "+ack.Status)
		return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody}, err
	})
	reporter, faults := recordFaults(t)
	worker.reporter = reporter
	for range 2 {
		answered = nil
		// This edge holds neither certificate, so it refuses both steps, each on its own.
		if err := worker.reconcile(t.Context()); err == nil || !slices.Equal(answered, []string{"certificate_a failed", "certificate_b failed"}) {
			t.Fatalf("answered %v, %v", answered, err)
		}
		if len(*faults) != 1 {
			t.Fatalf("the message left out was reported %d times", len(*faults))
		}
	}
	page = page[:1]
	if err := worker.Start(t.Context()); err != nil {
		t.Fatalf("a message left out ends the start: %v", err)
	}
}

// The same for the connections of the tunnels: one the registry cannot take does not stop the changes of the others.
func TestOneBadTunnelConnectionCostsOnlyItself(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	good, bad := durableWorkerAssignmentForTunnel(publicKey, thumbprint, "good"), durableWorkerAssignmentForTunnel(publicKey, thumbprint, "bad")
	fine := bad.ConfigContentHash
	bad.ConfigContentHash = "sha256:ABCDEF0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	admissions, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	source := &workerSnapshotSource{}
	reporter, faults := recordFaults(t)
	worker := &RouteWorker{
		Registry: route.NewRegistry(""), Source: source, Observer: &appendRouteObserver{}, State: node.New("edge_1"), Reporter: reporter,
		NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", Carrier: &workerCarrierProbe{}, DurableAdmissions: admissions,
		Ready: func(context.Context, []route.RouteRule) error { return nil }, Pulse: make(chan time.Time), DrainTimeout: time.Second,
	}
	for _, held := range []int{1, 1, 2} {
		if held == 2 {
			bad.ConfigContentHash = fine
		}
		source.snapshot = control.RouteSnapshot{Routes: []control.RouteAssignment{good, bad}, Complete: true, Canonical: true}
		if err := worker.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := admissions.Snapshot(); len(got) != held || !slices.ContainsFunc(got, func(a datacarrier.DurableAdmission) bool { return a.RouteID == good.RouteID }) || len(*faults) != 1 {
			t.Fatalf("held %+v with %d reports, want %d with 1", got, len(*faults), held)
		}
	}
}
