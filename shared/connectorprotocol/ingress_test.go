package connectorprotocol

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func ingressFixture(now time.Time) (IngressDecision, StreamOpen) {
	d := IngressDecision{Binding: IngressBinding{
		EnvironmentID: "env-1", AccountID: "account-1", TunnelID: "tunnel-1", ResourceGeneration: 1,
		RouteID: "route-1", RouteGeneration: 1, TargetID: "route-1", TargetGeneration: 1, HostID: "host-1", InstallationGeneration: 1,
		Audience: "public", ConnectionMethod: "edge", Protocol: "http", Hostname: "app.example.test", PathPrefix: "/",
		OriginScheme: "http", OriginAddress: "127.0.0.1:3000", TLSVerification: "not_applicable", PublicationID: "route-1", PublicationGeneration: 1},
		DecisionID: "decision-1", PolicyGeneration: 1, EdgeNodeID: "edge-1", EdgeProcessEpoch: "epoch-1234567890123456789012345678", ConnectorID: "connector-1", SessionID: "session-1", ProcessGeneration: 1, ConfigGeneration: 1, AssignmentGeneration: 1, Action: "view", IssuedAt: now, ExpiresAt: now.Add(IngressAuthorityLifetime)}
	o := StreamOpen{Protocol: ProtocolName, Version: ProtocolVersion, AccountID: d.Binding.AccountID, TunnelID: d.Binding.TunnelID, ConnectorID: d.ConnectorID, SessionID: d.SessionID, ProcessGeneration: 1, Generation: 1, RouteID: d.Binding.RouteID, RequestID: "request-1", Kind: "http"}
	return d, o
}

func TestReadIngressDecisionRetainsBodyReadCauseWithoutChangingDenial(t *testing.T) {
	for name, payload := range map[string][]byte{
		"header": {0, 0},
		"body":   {0, 0, 0, 8, '{', '}'},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadIngressDecision(bytes.NewReader(payload), time.Now().UTC())
			if !errors.Is(err, ErrIngressDenied) || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("read error=%v, want stable denial and original truncation cause", err)
			}
			if got := err.Error(); got != ErrIngressDenied.Error() {
				t.Fatalf("public error=%q, want fixed denial prose", got)
			}
		})
	}
}

func TestIngressExactIndependentAuthority(t *testing.T) {
	now := time.Now().UTC()
	d, o := ingressFixture(now)
	if err := d.Authorize(d, o, d.EdgeNodeID, d.EdgeProcessEpoch, now); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*IngressDecision){
		"target":       func(x *IngressDecision) { x.Binding.OriginAddress = "127.0.0.1:3001" },
		"resource":     func(x *IngressDecision) { x.Binding.ResourceGeneration++ },
		"route":        func(x *IngressDecision) { x.Binding.RouteGeneration++ },
		"publication":  func(x *IngressDecision) { x.Binding.PublicationGeneration++ },
		"policy":       func(x *IngressDecision) { x.PolicyGeneration++ },
		"assignment":   func(x *IngressDecision) { x.AssignmentGeneration++ },
		"session":      func(x *IngressDecision) { x.SessionID = "session-other" },
		"host":         func(x *IngressDecision) { x.Binding.HostID = "host-other" },
		"installation": func(x *IngressDecision) { x.Binding.InstallationGeneration++ },
		"edge":         func(x *IngressDecision) { x.EdgeProcessEpoch = "epoch-other123456789012345678901234" },
	} {
		t.Run(name, func(t *testing.T) {
			current := d
			mutate(&current)
			if d.Authorize(current, o, d.EdgeNodeID, d.EdgeProcessEpoch, now) == nil {
				t.Fatal("stale authority accepted")
			}
		})
	}
	if d.Validate(d.ExpiresAt) == nil {
		t.Fatal("expiry accepted")
	}
	d.Binding.Audience = "private"
	if d.Validate(now) == nil {
		t.Fatal("publication became viewer grant")
	}
}

func TestIngressStrictWireAndTCPBinding(t *testing.T) {
	now := time.Now().UTC()
	d, _ := ingressFixture(now)
	var wire bytes.Buffer
	if err := WriteIngressDecision(&wire, d, now); err != nil {
		t.Fatal(err)
	}
	got, err := ReadIngressDecision(&wire, now)
	if err != nil || got.Binding != d.Binding {
		t.Fatalf("roundtrip: %v", err)
	}
	d.Binding.Protocol = "tcp"
	d.Binding.OriginScheme = "tcp"
	d.Binding.PathPrefix = ""
	if d.Validate(now) == nil {
		t.Fatal("TCP without allocated listener accepted")
	}
	d.Binding.ListenerID = "listener-1"
	d.Binding.PublicPort = 5432
	if d.Validate(now) != nil {
		t.Fatal("valid opaque publication denied")
	}
	d.Binding.Protocol = "tls"
	d.Binding.ListenerID = "listener_tls_443"
	d.Binding.PublicPort = 443
	d.Binding.Hostname = "db.example.test"
	if d.Validate(now) != nil {
		t.Fatal("valid exact TLS pass-through publication denied")
	}
	d.Binding.OriginAddress = "169.254.169.254:80"
	if d.Validate(now) == nil {
		t.Fatal("nonloopback target accepted")
	}
	for address, want := range map[string]bool{"192.168.31.20:22": true, "nas.example.test:22": true, "169.254.169.254:80": false, "nas:22": false, "[fe80::1%eth0]:22": false} {
		d.Binding.OriginAddress, d.Binding.ServiceID = address, "pn_nas"
		if got := d.Validate(now) == nil; got != want {
			t.Errorf("service at %s: %v, want %v", address, got, want)
		}
		if d.Binding.ServiceID = ""; d.Validate(now) == nil {
			t.Errorf("typed %s accepted", address)
		}
	}
}

func TestIngressAuthorityAllowsBoundedClockLagWithoutExtendingExpiry(t *testing.T) {
	now := time.Now().UTC()
	d, open := ingressFixture(now)
	behind := now.Add(-850 * time.Millisecond)
	if err := d.Authorize(d, open, d.EdgeNodeID, d.EdgeProcessEpoch, behind); err != nil {
		t.Fatalf("fresh server authority rejected for clock lag: %v", err)
	}
	if d.Validate(now.Add(-MaxClockSkew)) != nil {
		t.Fatal("clock boundary rejected")
	}
	if d.Validate(now.Add(-MaxClockSkew-time.Nanosecond)) == nil {
		t.Fatal("future authority beyond clock bound accepted")
	}
	if d.Validate(d.ExpiresAt) == nil {
		t.Fatal("clock allowance extended expiry")
	}
	changed := d
	changed.Binding.RouteGeneration++
	if d.Authorize(changed, open, d.EdgeNodeID, d.EdgeProcessEpoch, behind) == nil {
		t.Fatal("clock allowance accepted changed route authority")
	}
}

func TestIngressNativeEvidenceExactPublisherAndAccessor(t *testing.T) {
	now := time.Now().UTC()
	d, open := ingressFixture(now)
	d.Binding.Audience = "private"
	d.PrincipalID, d.GrantID, d.GrantGeneration = "accessor-1", "nonce-1", 3
	q := PrivateAccessRequest{AccountID: d.Binding.AccountID, ResourceKind: "tunnel", ResourceID: d.Binding.TunnelID, RouteID: d.Binding.RouteID, Audience: "paperboat-tunnel-http", MachineID: d.PrincipalID, SessionID: "accessor-install-1", InstallationGeneration: 3, ExpiresAt: now.Add(time.Minute), Nonce: d.GrantID, ConnectorID: d.ConnectorID, CarrierSessionID: d.SessionID, RouteGeneration: d.Binding.RouteGeneration, SessionGeneration: 1, ProcessGeneration: d.ProcessGeneration, ConfigGeneration: d.ConfigGeneration, AssignmentGeneration: d.AssignmentGeneration, EdgeNodeID: d.EdgeNodeID, EdgeProcessEpoch: d.EdgeProcessEpoch, Protocol: "http", Method: "CONNECT", Host: d.Binding.Hostname, Path: "/", IdempotencyKey: "operation-1", RequestID: "request-1", CorrelationID: "correlation-1"}
	d.NativeAuthorization = &PrivateAccessOpen{Schema: PrivateAccessSchema, Kind: PrivateAccessKind, Grant: "signed-native-grant", Request: q}
	if d.Binding.HostID == q.MachineID || d.Authorize(d, open, d.EdgeNodeID, d.EdgeProcessEpoch, now) != nil {
		t.Fatal("independent accessor/publisher denied")
	}
	var wire bytes.Buffer
	if err := WriteIngressDecision(&wire, d, now); err != nil {
		t.Fatal(err)
	}
	decoded, err := ReadIngressDecision(&wire, now)
	if err != nil || decoded.NativeAuthorization == nil || *decoded.NativeAuthorization != *d.NativeAuthorization {
		t.Fatalf("native evidence roundtrip: %v", err)
	}
	for _, field := range []string{"grant", "hash", "accessor-install", "route", "config", "assignment", "node", "expired", "removed"} {
		t.Run(field, func(t *testing.T) {
			current := d
			evidence := *d.NativeAuthorization
			current.NativeAuthorization = &evidence
			switch field {
			case "grant":
				evidence.Grant = "other-grant"
			case "hash":
				evidence.Request.Path = "/other"
			case "accessor-install":
				evidence.Request.InstallationGeneration++
			case "route":
				current.Binding.RouteGeneration++
			case "config":
				current.ConfigGeneration++
			case "assignment":
				current.AssignmentGeneration++
			case "node":
				current.EdgeProcessEpoch = "epoch_other12345678901234567890"
			case "expired":
				evidence.Request.ExpiresAt = now
			case "removed":
				current.NativeAuthorization = nil
			}
			if d.Authorize(current, open, d.EdgeNodeID, d.EdgeProcessEpoch, now) == nil {
				t.Fatal("changed native authority admitted")
			}
		})
	}
}

func TestIngressVersionIgnoresPerAnswerValuesAndOrder(t *testing.T) {
	now := time.Now().UTC()
	a, b := IngressDecision{DecisionID: "decision_1", PolicyGeneration: 1}, IngressDecision{DecisionID: "decision_2", PolicyGeneration: 2}
	a.IssuedAt, a.ExpiresAt = now, now.Add(time.Second)
	one := []IngressDecision{a, b}
	version := IngressVersion(one, nil, nil, nil, nil, nil, nil, nil)
	a.DecisionID, a.IssuedAt, a.ExpiresAt = "decision_9", now.Add(time.Minute), now.Add(2*time.Minute)
	two := []IngressDecision{b, a}
	if again := IngressVersion(two, nil, nil, nil, nil, nil, nil, nil); again != version || two[0].PolicyGeneration != one[0].PolicyGeneration {
		t.Fatal("version depends on decision id, times or order")
	}
	a.PolicyGeneration = 3
	if IngressVersion([]IngressDecision{a, b}, nil, nil, nil, nil, nil, nil, nil) == version {
		t.Fatal("version ignores a changed decision")
	}
	slowed := func(host string, speed int64) string {
		throttled := []IngressThrottle{{Hostname: host, Workspace: "personal:account_1", BytesPerSecond: speed}}
		version := IngressVersion(one, throttled, nil, nil, nil, nil, nil, nil)
		if throttled[0].BytesPerSecond != speed {
			t.Fatal("the version took the speed out of the answer")
		}
		return version
	}
	if slowed("a.tunnel.test", 1000) != slowed("a.tunnel.test", 2000) || slowed("a.tunnel.test", 1000) == slowed("b.tunnel.test", 1000) {
		t.Fatal("the version follows a throttle's speed, or not which names are throttled")
	}
	if IngressVersion(one, nil, nil, nil, []IngressOffline{{Hostname: "asleep.tunnel.test"}}, nil, nil, nil) == IngressVersion(one, nil, nil, nil, nil, nil, nil, nil) {
		t.Fatal("version ignores an owner-offline temporary tunnel, so an edge would keep a stale list")
	}
	if IngressVersion(one, nil, nil, nil, nil, []IngressUnavailable{{Hostname: "withheld.tunnel.test"}}, nil, nil) == IngressVersion(one, nil, nil, nil, nil, nil, nil, nil) {
		t.Fatal("version ignores a route withheld for the server's failure, so its visitors would keep getting 404")
	}
}

// A file origin is one Inbox file id on the host, only behind an HTTP route.
func TestIngressFileOriginIsAnInboxFileID(t *testing.T) {
	d, _ := ingressFixture(time.Now())
	d.Binding.OriginScheme, d.Binding.OriginAddress = "file", "0123456789abcdef"
	if err := d.Binding.Validate(); err != nil {
		t.Fatalf("file origin: %v", err)
	}
	for _, address := range []string{"/etc/passwd", "0123456789ABCDEF", "127.0.0.1:3000", "0123456789abcdef0"} {
		d.Binding.OriginAddress = address
		if d.Binding.Validate() == nil {
			t.Fatalf("accepted file origin %q", address)
		}
	}
}

func TestIngressUnixTargetIsExactAndBounded(t *testing.T) {
	d, _ := ingressFixture(time.Now().UTC())
	d.Binding.Protocol = "http"
	d.Binding.OriginScheme = "unix"
	d.Binding.OriginAddress = "/tmp/paperboat-origin.sock"
	d.Binding.TLSVerification = "not_applicable"
	if err := d.Validate(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"relative.sock", "/tmp/../origin.sock", "/tmp/origin\x00.sock", "/tmp/origin\n.sock"} {
		mutated := d
		mutated.Binding.OriginAddress = address
		if mutated.Validate(time.Now().UTC()) == nil {
			t.Fatalf("accepted invalid Unix address %q", address)
		}
	}
}

// An existing admission's reply may outlive its credential deadline; a new stream's may not.
func TestReadAdmittedIngressDecisionAcceptsAnExpiredAdmissionButNewStreamsDoNot(t *testing.T) {
	now := time.Now().UTC()
	d, _ := ingressFixture(now)
	later := d.ExpiresAt.Add(time.Second)
	var wire bytes.Buffer
	if err := WriteIngressDecision(&wire, d, now); err != nil {
		t.Fatal(err)
	}
	frame := wire.Bytes()
	if _, err := ReadAdmittedIngressDecision(bytes.NewReader(frame), later); err != nil {
		t.Fatalf("admitted reply after its deadline: %v", err)
	}
	if _, err := ReadIngressDecision(bytes.NewReader(frame), later); !errors.Is(err, ErrIngressDenied) {
		t.Fatalf("new stream after the deadline: %v", err)
	}
}

// The decision the edge writes to the agent never carries the visitor assertion (the app gets it as a
// header), and a route that is not pinned carries no tls_pin key at all.
func TestIngressDecisionOnTheStreamCarriesOnlyWhatTheAgentChecks(t *testing.T) {
	now := time.Now().UTC()
	d, _ := ingressFixture(now)
	d.VisitorAssertion = "signed.visitor.jwt"
	var wire bytes.Buffer
	if err := WriteIngressDecision(&wire, d, now); err != nil {
		t.Fatal(err)
	}
	if body := wire.String(); strings.Contains(body, "visitor") || strings.Contains(body, "tls_pin") {
		t.Fatalf("stream decision = %s", body[4:])
	}
}

// A draining carrier's open stream may follow the same machine's successor carrier only: any other change revokes.
func TestIngressSameAccessAllowsOnlyACarrierChange(t *testing.T) {
	now := time.Now().UTC()
	d, _ := ingressFixture(now)
	d.Binding.Audience, d.PrincipalID, d.GrantID, d.GrantGeneration = "private", "viewer-1", "grant-1", 1
	successor := d
	successor.Binding.TunnelID, successor.ConnectorID, successor.SessionID = "tunnel-2", "connector-2", "session-2"
	successor.ProcessGeneration, successor.ConfigGeneration = 2, 2
	successor.DecisionID, successor.IssuedAt, successor.ExpiresAt, successor.VisitorAssertion = "decision-2", now.Add(time.Second), now.Add(2*time.Second), "visitor"
	if !d.SameAccess(successor) {
		t.Fatal("a successor carrier of the same route and viewer was refused")
	}
	for name, mutate := range map[string]func(*IngressDecision){
		"audience":   func(x *IngressDecision) { x.Binding.Audience = "public" },
		"host":       func(x *IngressDecision) { x.Binding.HostID = "host-2" },
		"route":      func(x *IngressDecision) { x.Binding.RouteID = "route-2" },
		"generation": func(x *IngressDecision) { x.Binding.RouteGeneration++ },
		"policy":     func(x *IngressDecision) { x.PolicyGeneration++ },
		"grant":      func(x *IngressDecision) { x.GrantGeneration++ },
		"viewer":     func(x *IngressDecision) { x.PrincipalID = "viewer-2" },
		"edge":       func(x *IngressDecision) { x.EdgeProcessEpoch = "epoch-other" },
		"native":     func(x *IngressDecision) { x.NativeAuthorization = &PrivateAccessOpen{} },
	} {
		next := successor
		mutate(&next)
		if d.SameAccess(next) {
			t.Fatalf("%s change was accepted as a carrier handover", name)
		}
	}
}
