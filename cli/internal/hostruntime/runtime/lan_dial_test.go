//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/controlbackoff"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/admission"
)

type lanAuthorityAnswer struct {
	id, network  string
	kind, target string // empty kind: no service in the answer (exit)
	denied       []string
	err          error
}

// lanTestDialer returns a dialer whose server answer, DNS answers and dials the test controls; dialed records every
// address it was asked to connect to.
func lanTestDialer(answer *lanAuthorityAnswer, dns map[string][]string, dialed *[]string) *lanDialer {
	d := newLANDialer(func(context.Context, nativeprivate.Binding) (nativePrivateAuthority, error) {
		if answer.err != nil {
			return nativePrivateAuthority{}, answer.err
		}
		authority := nativePrivateAuthority{ExpiresAt: time.Now().Add(30 * time.Second), Denied: answer.denied}
		if answer.kind != "" {
			authority.Service = &struct {
				ID      string `json:"id"`
				Kind    string `json:"kind"`
				Target  string `json:"target"`
				Network string `json:"network"`
			}{answer.id, answer.kind, answer.target, answer.network}
		}
		return authority, nil
	}, "machine_a", "boot_a", 7)
	d.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		var addrs []netip.Addr
		for _, text := range dns[host] {
			addrs = append(addrs, netip.MustParseAddr(text))
		}
		if len(addrs) == 0 {
			return nil, errors.New("no such host")
		}
		return addrs, nil
	}
	d.interfaces = func() ([]netip.Prefix, error) {
		return []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24"), netip.MustParsePrefix("127.0.0.1/8"), netip.MustParsePrefix("fd12::10/64"), netip.MustParsePrefix("2001:db8:1::10/64")}, nil
	}
	d.dial = func(_ context.Context, network, address string) (net.Conn, error) {
		*dialed = append(*dialed, address)
		client, peer := net.Pipe()
		_ = peer.Close()
		return client, nil
	}
	return d
}

func lanDialBinding(kind, target string) nativeprivate.Binding {
	_, port, _ := net.SplitHostPort(target)
	return nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: kind, ResourceID: "machine_a", OwnerEndpointID: "machine_a", RouteID: "tcp:" + port, ResourceGeneration: 1, RouteGeneration: 1, TargetGeneration: 1,
		Protocol: "tcp", TargetScheme: "tcp", TargetAddress: target, ExpiresAt: time.Now().Add(time.Minute), InstallationGeneration: 7, BootID: "boot_a", PolicyGeneration: 2, AnnouncementGeneration: 3,
		UserID: "user_a", CLIClientSessionID: "cli_a", AccessSessionID: "access_a"}
}

// admitAndDial runs the validator then the dialer, as ServeNativePrivateTCP does.
func admitAndDial(d *lanDialer, b nativeprivate.Binding) error {
	if err := d.validate(context.Background(), b); err != nil {
		return err
	}
	conn, err := d.Dial(context.Background(), b)
	if conn != nil {
		_ = conn.Close()
	}
	return err
}

func TestLANDialHostNameResolvesOnThisMachineAndDialsTheCheckedLiteral(t *testing.T) {
	var dialed []string
	d := lanTestDialer(&lanAuthorityAnswer{kind: "host", target: "nas.example.test"}, map[string][]string{"nas.example.test": {"192.168.1.20"}}, &dialed)
	if err := admitAndDial(d, lanDialBinding(nativeprivate.KindLANService, "nas.example.test:445")); err != nil {
		t.Fatal(err)
	}
	if len(dialed) != 1 || dialed[0] != "192.168.1.20:445" {
		t.Fatalf("dialed %v, want the checked literal only", dialed)
	}
}

func TestLANDialRefusesNamesResolvingToBlockedAddresses(t *testing.T) {
	for name, answers := range map[string][]string{
		"loopback":          {"127.0.0.1"},
		"loopback v6":       {"::1"},
		"metadata":          {"169.254.169.254"},
		"metadata v6":       {"fd00:ec2::254"},
		"alibaba metadata":  {"100.100.100.200"},
		"link-local":        {"169.254.10.1"},
		"link-local v6":     {"fe80::1"},
		"own address":       {"192.168.1.10"},
		"own address v6":    {"fd12::10"},
		"own address nat64": {"64:ff9b::c0a8:10a"},
		"own address 6to4":  {"2002:c0a8:10a::1"},
		"own broadcast":     {"192.168.1.255"},
		"broadcast":         {"255.255.255.255"},
		"unspecified":       {"0.0.0.0"},
		"multicast":         {"224.0.0.251"},
		"mapped loopback":   {"::ffff:127.0.0.1"},
		"nat64 metadata":    {"64:ff9b::a9fe:a9fe"},
		"mixed answers":     {"192.168.1.20", "127.0.0.1"},
		"mixed metadata":    {"169.254.169.254", "192.168.1.20"},
	} {
		t.Run(name, func(t *testing.T) {
			var dialed []string
			d := lanTestDialer(&lanAuthorityAnswer{kind: "host", target: "nas.example.test"}, map[string][]string{"nas.example.test": answers}, &dialed)
			err := admitAndDial(d, lanDialBinding(nativeprivate.KindLANService, "nas.example.test:22"))
			if !errors.Is(err, errLANTargetRefused) || !errors.Is(err, server.ErrNativePrivateBinding) || len(dialed) != 0 {
				t.Fatalf("err=%v dialed=%v, want a refusal before any dial", err, dialed)
			}
		})
	}
}

// DNS rebinding: the name resolves to a LAN address once, then to loopback. The flow dials the address checked when
// it was admitted, and a later flow is checked again.
func TestLANDialDialsTheCheckedLiteralUnderRebinding(t *testing.T) {
	var dialed []string
	dns := map[string][]string{"nas.example.test": {"192.168.1.20"}}
	d := lanTestDialer(&lanAuthorityAnswer{kind: "host", target: "nas.example.test"}, dns, &dialed)
	lookups := 0
	lookup := d.lookup
	d.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		lookups++
		if end, ok := ctx.Deadline(); !ok || time.Until(end) < 6*time.Second {
			t.Error("a dead first name server takes 5 s, and nothing is left to ask the next one")
		}
		addrs, err := lookup(ctx, host)
		dns["nas.example.test"] = []string{"127.0.0.1"} // the next answer rebinds to loopback
		return addrs, err
	}
	b := lanDialBinding(nativeprivate.KindLANService, "nas.example.test:22")
	if err := admitAndDial(d, b); err != nil || lookups != 1 || len(dialed) != 1 || dialed[0] != "192.168.1.20:22" {
		t.Fatalf("err=%v lookups=%d dialed=%v", err, lookups, dialed)
	}
	if err := admitAndDial(d, b); !errors.Is(err, errLANTargetRefused) || len(dialed) != 1 {
		t.Fatalf("rebound answer: err=%v dialed=%v", err, dialed)
	}
}

func TestLANDialSubnetContainment(t *testing.T) {
	var dialed []string
	answer := &lanAuthorityAnswer{kind: "subnet", target: "192.168.1.0/24"}
	d := lanTestDialer(answer, nil, &dialed)
	if err := admitAndDial(d, lanDialBinding(nativeprivate.KindLANService, "192.168.1.20:80")); err != nil || len(dialed) != 1 || dialed[0] != "192.168.1.20:80" {
		t.Fatalf("inside the subnet: err=%v dialed=%v", err, dialed)
	}
	for _, target := range []string{"192.168.2.20:80", "10.0.0.1:80", "nas.example.test:80"} {
		if err := d.validate(context.Background(), lanDialBinding(nativeprivate.KindLANService, target)); !errors.Is(err, admission.ErrRevoked) {
			t.Errorf("%s outside the subnet admitted: %v", target, err)
		}
	}
	// The machine's own address and the subnet's broadcast are inside the CIDR and still refused.
	for _, target := range []string{"192.168.1.10:80", "192.168.1.255:80"} {
		if err := admitAndDial(d, lanDialBinding(nativeprivate.KindLANService, target)); !errors.Is(err, errLANTargetRefused) {
			t.Errorf("%s: err=%v, want refused", target, err)
		}
	}
	answer.target = "192.168.1.0/16" // not canonical
	if err := d.validate(context.Background(), lanDialBinding(nativeprivate.KindLANService, "192.168.1.20:80")); !errors.Is(err, admission.ErrRevoked) {
		t.Fatalf("non-canonical subnet admitted: %v", err)
	}
}

func TestLANDialHostMustBeThePublishedTarget(t *testing.T) {
	var dialed []string
	answer := &lanAuthorityAnswer{kind: "host", target: "192.168.1.20"}
	d := lanTestDialer(answer, map[string][]string{"nas.example.test": {"192.168.1.20"}}, &dialed)
	if err := admitAndDial(d, lanDialBinding(nativeprivate.KindLANService, "192.168.1.20:22")); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"192.168.1.21:22", "nas.example.test:22"} {
		if err := d.validate(context.Background(), lanDialBinding(nativeprivate.KindLANService, target)); !errors.Is(err, admission.ErrRevoked) {
			t.Errorf("%s admitted for the published host 192.168.1.20: %v", target, err)
		}
	}
	answer.kind, answer.target = "", ""
	if err := d.validate(context.Background(), lanDialBinding(nativeprivate.KindLANService, "192.168.1.20:22")); !errors.Is(err, admission.ErrRevoked) {
		t.Fatalf("LAN binding admitted without a service in the answer: %v", err)
	}
}

func TestLANDialExitRefusesPrivateAddresses(t *testing.T) {
	var dialed []string
	d := lanTestDialer(&lanAuthorityAnswer{}, map[string][]string{"www.example.test": {"203.0.113.5"}, "intranet.example.test": {"203.0.113.5", "10.0.0.8"}}, &dialed)
	if err := admitAndDial(d, lanDialBinding(nativeprivate.KindExit, "www.example.test:443")); err != nil || len(dialed) != 1 || dialed[0] != "203.0.113.5:443" {
		t.Fatalf("public exit target: err=%v dialed=%v", err, dialed)
	}
	for _, target := range []string{"10.0.0.8:443", "172.16.0.1:443", "192.168.1.20:443", "100.64.0.1:443", "[fd00::1]:443", "intranet.example.test:443", "[2001:db8:1::20]:443"} {
		if err := admitAndDial(d, lanDialBinding(nativeprivate.KindExit, target)); !errors.Is(err, errLANTargetRefused) {
			t.Errorf("exit to %s: err=%v, want refused", target, err)
		}
	}
	if len(dialed) != 1 {
		t.Fatalf("refused exit targets were dialed: %v", dialed)
	}
}

func TestLANDialRequiresAdmissionAndThisMachine(t *testing.T) {
	var dialed []string
	answer := &lanAuthorityAnswer{kind: "subnet", target: "192.168.1.0/24"}
	d := lanTestDialer(answer, nil, &dialed)
	b := lanDialBinding(nativeprivate.KindLANService, "192.168.1.20:22")
	if _, err := d.Dial(context.Background(), b); !errors.Is(err, server.ErrNativePrivateBinding) || len(dialed) != 0 {
		t.Fatalf("unadmitted binding dialed: err=%v dialed=%v", err, dialed)
	}
	for _, change := range []func(*nativeprivate.Binding){func(b *nativeprivate.Binding) { b.OwnerEndpointID, b.ResourceID = "machine_b", "machine_b" },
		func(b *nativeprivate.Binding) { b.BootID = "boot_b" }, func(b *nativeprivate.Binding) { b.InstallationGeneration = 8 }, func(b *nativeprivate.Binding) { b.ResourceKind = "machine_service" }} {
		mutated := b
		change(&mutated)
		if err := d.validate(context.Background(), mutated); !errors.Is(err, admission.ErrRevoked) {
			t.Errorf("foreign binding admitted: %v", err)
		}
	}
	answer.err = admission.ErrRevoked
	if err := d.validate(context.Background(), b); !errors.Is(err, admission.ErrRevoked) {
		t.Fatalf("server revocation not passed on: %v", err)
	}
}

// One access session cannot fill the machine's admission table; other sessions still get in.
func TestLANDialScopesAreBoundedPerAccessSession(t *testing.T) {
	var dialed []string
	d := lanTestDialer(&lanAuthorityAnswer{kind: "subnet", target: "192.168.0.0/16"}, nil, &dialed)
	for index := range lanScopesPerGrant {
		target := netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 168, 2, byte(index + 1)}), 22).String()
		if err := d.validate(context.Background(), lanDialBinding(nativeprivate.KindLANService, target)); err != nil {
			t.Fatalf("admission %d: %v", index, err)
		}
	}
	if err := d.validate(context.Background(), lanDialBinding(nativeprivate.KindLANService, "192.168.3.1:22")); err == nil || errors.Is(err, admission.ErrRevoked) {
		t.Fatalf("admission past the per-session bound: %v", err)
	}
	// Flows that dialed no longer count: a browser through an exit node keeps more than this many open.
	for index := range lanScopesPerGrant {
		target := netip.AddrPortFrom(netip.AddrFrom4([4]byte{192, 168, 2, byte(index + 1)}), 22).String()
		if _, err := d.Dial(context.Background(), lanDialBinding(nativeprivate.KindLANService, target)); err != nil {
			t.Fatalf("dial %d: %v", index, err)
		}
		if err := d.validate(context.Background(), lanDialBinding(nativeprivate.KindLANService, target)); err != nil { // the running flow's renewal
			t.Fatalf("renewal %d: %v", index, err)
		}
	}
	if err := d.validate(context.Background(), lanDialBinding(nativeprivate.KindLANService, "192.168.3.1:22")); err != nil {
		t.Fatalf("admission while %d flows run: %v", lanScopesPerGrant, err)
	}
	other := lanDialBinding(nativeprivate.KindLANService, "192.168.3.1:22")
	other.AccessSessionID = "access_b"
	if err := d.validate(context.Background(), other); err != nil {
		t.Fatalf("another session was locked out: %v", err)
	}
}

// Loopback kinds dial their signed target unchanged.
func TestLANDialLeavesLoopbackKindsAlone(t *testing.T) {
	var dialed []string
	d := lanTestDialer(&lanAuthorityAnswer{}, nil, &dialed)
	b := lanDialBinding("machine_service", "127.0.0.1:5432")
	if conn, err := d.Dial(context.Background(), b); err != nil || len(dialed) != 1 || dialed[0] != "127.0.0.1:5432" {
		t.Fatalf("err=%v dialed=%v", err, dialed)
	} else {
		_ = conn.Close()
	}
}

// The authorize call carries the LAN kind and returns the published service.
func TestAuthorizeNativePrivateReturnsTheService(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Expected nativeprivate.Binding `json:"expected"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Expected.ResourceKind != nativeprivate.KindLANService || body.Expected.TargetAddress != "192.168.1.20:22" {
			t.Error("wrong expected binding", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"expires_at": time.Now().Add(time.Minute), "service": map[string]any{"kind": "host", "target": "192.168.1.20"}}})
	}))
	defer srv.Close()
	s := &runtimeObservationSender{endpoint: srv.URL + "/v1/runtime-observations", machineID: "machine_a", environmentID: "env_a", tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: srv.Client()}
	authority, err := s.authorizeNativePrivate(context.Background(), lanDialBinding(nativeprivate.KindLANService, "192.168.1.20:22"))
	if err != nil || authority.Service == nil || authority.Service.Kind != "host" || authority.Service.Target != "192.168.1.20" {
		t.Fatalf("authority=%+v err=%v", authority, err)
	}
}

// A request held back after the server refused this machine's sign-in is a refusal, not an outage.
func TestAuthorizeNativePrivateHeldBackIsRefused(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked++; w.WriteHeader(http.StatusUnauthorized) }))
	defer srv.Close()
	client := &http.Client{Transport: &controlbackoff.Transport{Base: http.DefaultTransport}}
	s := &runtimeObservationSender{endpoint: srv.URL + "/v1/runtime-observations", machineID: "machine_a", environmentID: "env_a", tokens: livenessObservationTokenSource{}, proofs: livenessObservationProofSource{}, operationID: func() (string, error) { return "operation_a", nil }, client: client}
	for range 2 {
		if _, err := s.authorizeNativePrivate(t.Context(), lanDialBinding(nativeprivate.KindExit, "192.0.2.20:443")); !errors.Is(err, admission.ErrRevoked) {
			t.Fatalf("after %d requests: %v", asked, err)
		}
	}
	if asked != 1 {
		t.Fatalf("%d requests: the second was not held back", asked)
	}
}

// A rule that denies an IP or a range of a published subnet is about the address dialed now: a followed device that moves
// onto it is closed, off it open again, and a running flow ends when the rule comes.
func TestLANDialRefusesDeniedAddressesOfASubnet(t *testing.T) {
	var dialed []string
	answer := &lanAuthorityAnswer{kind: "subnet", target: "192.168.1.0/24", denied: []string{"192.168.1.50", "192.168.1.64/28"}}
	d := lanTestDialer(answer, map[string][]string{"cam.example.test": {"192.168.1.50"}}, &dialed)
	device := netip.MustParseAddr("192.168.1.20")
	d.follows = func(ip netip.Addr) bool { return ip == device }
	d.movedFrom = func(_ context.Context, ip netip.Addr) bool { return ip != device }
	at := func(ip string) nativeprivate.Binding {
		device = netip.MustParseAddr(ip)
		return lanDialBinding(nativeprivate.KindLANService, ip+":22")
	}
	for _, step := range []struct {
		ip   string
		want bool
	}{{"192.168.1.20", true}, {"192.168.1.50", false}, {"192.168.1.70", false}, {"192.168.1.51", true}, {"192.168.1.80", true}} {
		dialed = nil
		err := admitAndDial(d, at(step.ip))
		if step.want && (err != nil || len(dialed) != 1 || dialed[0] != step.ip+":22") || !step.want && (!errors.Is(err, server.ErrPrivateTargetDenied) || len(dialed) != 0) {
			t.Errorf("the device at %s: %v, dialed %v, want open %v", step.ip, err, dialed, step.want)
		}
	}
	running := at("192.168.1.51")
	if err := d.validate(t.Context(), running); err != nil {
		t.Fatalf("renewal: %v", err)
	}
	answer.denied = []string{"192.168.1.51"}
	if err := d.validate(t.Context(), running); !errors.Is(err, admission.ErrRevoked) {
		t.Fatalf("a deny added later kept the flow: %v", err)
	}
	// A Device published by name, whose name leads to a denied address of the network.
	answer.kind, answer.target, answer.denied, dialed = "host", "cam.example.test", []string{"192.168.1.48/28"}, nil
	if err := admitAndDial(d, lanDialBinding(nativeprivate.KindLANService, "cam.example.test:22")); !errors.Is(err, server.ErrPrivateTargetDenied) || len(dialed) != 0 {
		t.Fatalf("a name of a denied address: %v, dialed %v", err, dialed)
	}
}

// A host an access rule denies stays closed when a name or a wider route leads to it, and a rule added later ends the flow.
func TestLANDialRefusesDeniedTargets(t *testing.T) {
	var dialed []string
	dns := map[string][]string{"alias.example.test": {"93.184.216.40"}, "db.example.test": {"93.184.216.50"}, "other.example.test": {"93.184.216.50"}, "free.example.test": {"93.184.216.60"}}
	answer := &lanAuthorityAnswer{denied: []string{"93.184.216.40", "10.4.0.0/16", "db.example.test", "gone.example.test"}}
	d := lanTestDialer(answer, dns, &dialed)
	lookup := d.lookup
	d.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		if host == "gone.example.test" {
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		}
		return lookup(ctx, host)
	}
	for _, target := range []string{"93.184.216.40:443", "alias.example.test:443", "other.example.test:443"} {
		if err := admitAndDial(d, lanDialBinding(nativeprivate.KindExit, target)); !errors.Is(err, server.ErrPrivateTargetDenied) || len(dialed) != 0 {
			t.Errorf("%s: %v, dialed %v; want refused by the access rule", target, err, dialed)
		}
	}
	free := lanDialBinding(nativeprivate.KindExit, "free.example.test:443")
	if err := admitAndDial(d, free); err != nil {
		t.Fatalf("a host nothing denies: %v", err)
	}
	if err := d.validate(t.Context(), free); err != nil {
		t.Fatalf("renewal: %v", err)
	}
	answer.denied = []string{"93.184.216.60"}
	if err := d.validate(t.Context(), free); !errors.Is(err, admission.ErrRevoked) {
		t.Fatalf("a deny added later kept the flow: %v", err)
	}
	// A denied name known before stays closed while DNS fails. Its last answer opens the other hosts only while it is fresh:
	// the name may lead to any of them by now.
	answer.denied = []string{"db.example.test"}
	delete(dns, "db.example.test")
	if err := admitAndDial(d, lanDialBinding(nativeprivate.KindExit, "93.184.216.71:443")); err != nil {
		t.Fatalf("another host while the last answer is fresh: %v", err)
	}
	d.deniedNames["db.example.test"] = deniedName{addrs: d.deniedNames["db.example.test"].addrs}
	if err := admitAndDial(d, lanDialBinding(nativeprivate.KindExit, "93.184.216.50:443")); !errors.Is(err, server.ErrPrivateTargetDenied) {
		t.Fatalf("denied name while DNS fails: %v", err)
	}
	for range 2 { // a failed lookup makes the old answer no newer
		if err := admitAndDial(d, lanDialBinding(nativeprivate.KindExit, "93.184.216.72:443")); err == nil {
			t.Fatal("dialed another host on an answer that is too old")
		}
	}
	// What cannot be looked up now refuses instead of guessing.
	answer.denied = []string{"unknown.example.test"}
	if err := admitAndDial(d, lanDialBinding(nativeprivate.KindExit, "93.184.216.70:443")); err == nil {
		t.Fatal("dialed while a denied name could not be resolved")
	}
}

// The server away for longer than an admission lasts does not make the machine forget what a running flow is connected to:
// a deny that comes after it, by name, still ends the flow. When the flow ends, so does the record.
func TestLANDialRemembersARunningFlowThroughAnOutage(t *testing.T) {
	var dialed []string
	answer := &lanAuthorityAnswer{kind: "host", target: "nas.example.test"}
	d := lanTestDialer(answer, map[string][]string{"nas.example.test": {"192.168.1.50"}, "db.example.test": {"192.168.1.50"}}, &dialed)
	binding := lanDialBinding(nativeprivate.KindLANService, "nas.example.test:22")
	key := lanScopeKey{binding.AccessSessionID, binding.ResourceKind, binding.TargetAddress}
	if err := d.validate(t.Context(), binding); err != nil {
		t.Fatal(err)
	}
	flow, end := context.WithCancel(t.Context())
	defer end()
	if _, err := d.Dial(flow, binding); err != nil {
		t.Fatal(err)
	}
	expire := func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		scope := d.scopes[key]
		scope.until = time.Now().Add(-time.Minute)
		d.scopes[key] = scope
	}
	other := lanDialBinding(nativeprivate.KindLANService, "nas.example.test:80") // its admission sweeps what expired
	expire()
	if err := d.validate(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	answer.denied = []string{"db.example.test"}
	if err := d.validate(t.Context(), binding); !errors.Is(err, admission.ErrRevoked) {
		t.Fatalf("a deny by name after an outage kept the flow: %v", err)
	}
	end()
	answer.denied = nil
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		expire()
		if err := d.validate(t.Context(), other); err != nil {
			t.Fatal(err)
		}
		d.mu.Lock()
		scope, kept := d.scopes[key]
		d.mu.Unlock()
		if !kept {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still kept after the flow ended: %+v", scope)
		}
	}
}

// The machine's log and diagnostics carry a failure's text: neither a dial nor a lookup failure names what was asked
// for, and the client still learns a refusal from a timeout.
func TestLANDialFailuresNameNoTarget(t *testing.T) {
	var dialed []string
	d := lanTestDialer(&lanAuthorityAnswer{kind: "host", target: "nas.example.test"}, map[string][]string{"nas.example.test": {"192.168.1.20"}}, &dialed)
	binding := lanDialBinding(nativeprivate.KindLANService, "nas.example.test:445")
	address := net.TCPAddrFromAddrPort(netip.MustParseAddrPort("192.168.1.20:445"))
	silent := func(err error) {
		t.Helper()
		for _, part := range []string{"nas", "192.168", "445"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("the failure names its target: %v", err)
			}
		}
	}
	d.dial = func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Addr: address, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	}
	err := admitAndDial(d, binding)
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a refusal is lost: %v", err)
	}
	silent(err)
	d.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return nil, &net.DNSError{Err: "read udp 192.168.1.1:53: i/o timeout", Name: "nas.example.test", IsTimeout: true}
	}
	err = admitAndDial(d, binding)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a timeout is lost: %v", err)
	}
	silent(err)
}
