package main

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

func tunnelConfig() selfhost.Config {
	return selfhost.Config{Listen: "[::]:7277", Components: []selfhost.Component{{Capability: "tunnel", TCPPort: 7272, QUICPort: 7273}}}
}

func doctorFixture(t *testing.T, outgoing string, answers map[string]string, probe containers.PortProbe, probeErr error) (doctorDeps, *strings.Builder) {
	f := newFakeHost(t, outgoing)
	f.answers = answers
	deps := doctorDeps{
		run:    f.run,
		paths:  f.paths,
		probe:  func(context.Context, string, int, string) (containers.PortProbe, error) { return probe, probeErr },
		listen: func(string) (int, func(), error) { return 25000, func() {}, nil },
		ingress: func(context.Context, string) (containers.IngressState, error) {
			return containers.IngressState{Verified: true}, nil
		},
	}
	return deps, &strings.Builder{}
}

func TestDoctorPassesWhenEverythingIsOpen(t *testing.T) {
	deps, out := doctorFixture(t, "60000 65535", map[string]string{"nft list table inet " + edgeGuardTable: ""}, containers.PortProbe{Reachable: true, Detail: "connected"}, nil)
	if err := runDoctor(t.Context(), tunnelConfig(), deps, out); err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if strings.Contains(out.String(), "FIX") {
		t.Fatalf("unexpected FIX:\n%s", out)
	}
}

// The server's probes of its own machine never pass the provider's firewall, so an answer there proves nothing about it.
func TestDoctorOnTheServersMachineClaimsNothingAboutTheProvidersFirewall(t *testing.T) {
	deps, out := doctorFixture(t, "60000 65535", map[string]string{"nft list table inet " + edgeGuardTable: ""}, containers.PortProbe{Reachable: true, Detail: "connected"}, nil)
	deps.ownServer = true
	if err := runDoctor(t.Context(), tunnelConfig(), deps, out); err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if strings.Contains(out.String(), "reachable from") {
		t.Errorf("claims a look from outside:\n%s", out)
	}
	for _, want := range []string{"ok   test port 25000/tcp is open on this machine", "ok   TCP 7272 (tunnel) is open on this machine", "firewall can't be checked from this machine", "allow inbound TCP 80, 443, 7272, 7277, 10000-59999 and UDP 443, 7273, 10000-59999 from"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestDoctorNamesTheMissingRule(t *testing.T) {
	for detail, want := range map[string]string{
		"timeout":     "cloud firewall",
		"unreachable": "rejected by the network (unreachable)",
		"refused":     "nothing listened",
	} {
		deps, out := doctorFixture(t, "60000 65535", nil, containers.PortProbe{Detail: detail}, nil)
		err := runDoctor(t.Context(), tunnelConfig(), deps, out)
		var command commandError
		if !errors.As(err, &command) || !strings.Contains(out.String(), want) {
			t.Errorf("%s: err %v, output:\n%s", detail, err, out)
		}
		if detail == "timeout" && !strings.Contains(out.String(), "10000-59999") {
			t.Errorf("timeout advice does not print the cloud rule:\n%s", out)
		}
	}
}

func TestDoctorReportsAWrongOutgoingRangeAndAClosedHostFirewall(t *testing.T) {
	answers := map[string]string{"iptables -S INPUT": "-P INPUT ACCEPT\n-A INPUT -j REJECT --reject-with icmp-host-prohibited\n"} // rule missing: -C fails
	deps, out := doctorFixture(t, "32768 60999", answers, containers.PortProbe{Reachable: true, Detail: "connected"}, nil)
	if err := runDoctor(t.Context(), tunnelConfig(), deps, out); err == nil {
		t.Fatalf("doctor passed:\n%s", out)
	}
	for _, want := range []string{"outgoing port range is \"32768 60999\"", "iptables host firewall does not allow TCP 80, 443, 7272, 7277, 10000-59999 and UDP 443, 7273, 10000-59999"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestDoctorReportsAFailedProbeCall(t *testing.T) {
	deps, out := doctorFixture(t, "60000 65535", nil, containers.PortProbe{}, errors.New("HTTP 503"))
	if err := runDoctor(t.Context(), tunnelConfig(), deps, out); err == nil || !strings.Contains(out.String(), "could not check test port 25000/udp") {
		t.Fatalf("err %v output:\n%s", err, out)
	}
}

// A refused probe or endpoint-host check shows the reference the server answered under, so the FIX line can be found
// in the server's reports.
func TestDoctorFixLinesNameTheAnsweredReference(t *testing.T) {
	refused := containers.ResponseError{Step: "probe the port", Status: 500, SupportReference: "support_00000000-0000-4000-8000-000000000001"}
	deps, out := doctorFixture(t, "60000 65535", nil, containers.PortProbe{}, refused)
	deps.ingress = func(context.Context, string) (containers.IngressState, error) {
		return containers.IngressState{}, refused
	}
	_ = runDoctor(t.Context(), tunnelConfig(), deps, out)
	named := "(" + refused.Error() + " (support reference " + refused.SupportReference + "))"
	for _, want := range []string{"the control plane could not check test port 25000/tcp " + named, "could not read the endpoint host status from the control plane " + named} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}

func TestDoctorSkipsRelayOnlyInstallations(t *testing.T) {
	deps, out := doctorFixture(t, "32768 60999", nil, containers.PortProbe{}, nil)
	deps.probe = func(context.Context, string, int, string) (containers.PortProbe, error) {
		t.Fatal("probed a relay-only node")
		return containers.PortProbe{}, nil
	}
	if err := runDoctor(t.Context(), selfhost.Config{Components: []selfhost.Component{{Capability: "relay"}}}, deps, out); err != nil {
		t.Fatal(err)
	}
}

func TestTestListenerEchoesTheNonceInsideThePublicRange(t *testing.T) {
	port, stop, err := listenTestPort("the-nonce-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if !edgeports.PublicTCP(port) {
		t.Fatalf("port %d outside the public range", port)
	}
	connection, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	got, _ := io.ReadAll(connection)
	if string(got) != "the-nonce-0123456789" {
		t.Fatalf("echo = %q", got)
	}
	// Over UDP only the nonce itself is answered, so the port is no use to reflect anything off.
	packets, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer packets.Close()
	_, _ = packets.Write([]byte("anything else"))
	_, _ = packets.Write([]byte("the-nonce-0123456789"))
	_ = packets.SetReadDeadline(time.Now().Add(5 * time.Second))
	answer := make([]byte, 64)
	if n, err := packets.Read(answer); err != nil || string(answer[:n]) != "the-nonce-0123456789" {
		t.Fatalf("udp echo = %q, %v", answer[:n], err)
	}
}

func TestDoctorReportsEndpointHostVerificationWithTheFix(t *testing.T) {
	config := tunnelConfig()
	config.EndpointHost = "edge.example.test"
	for reason, want := range map[string]string{
		"unresolved":        "add an A/AAAA record",
		"unreachable":       "open TCP 443",
		"identity_mismatch": "points at another machine",
		"pending":           "wait a minute",
	} {
		deps, out := doctorFixture(t, "60000 65535", map[string]string{"nft list table inet " + edgeGuardTable: ""}, containers.PortProbe{Reachable: true, Detail: "connected"}, nil)
		deps.ingress = func(context.Context, string) (containers.IngressState, error) {
			return containers.IngressState{Reason: reason}, nil
		}
		if err := runDoctor(t.Context(), config, deps, out); err == nil {
			t.Fatalf("%s: an unverified endpoint host passed doctor:\n%s", reason, out)
		}
		if !strings.Contains(out.String(), "FIX  the control plane has not verified edge.example.test") || !strings.Contains(out.String(), want) {
			t.Fatalf("%s: advice lacks %q:\n%s", reason, want, out)
		}
	}
	deps, out := doctorFixture(t, "60000 65535", map[string]string{"nft list table inet " + edgeGuardTable: ""}, containers.PortProbe{Reachable: true, Detail: "connected"}, nil)
	if err := runDoctor(t.Context(), config, deps, out); err != nil || !strings.Contains(out.String(), "ok   the control plane verified edge.example.test reaches this node") {
		t.Fatalf("verified endpoint host not reported: %v\n%s", err, out)
	}
}

func TestDoctorChecksEveryNodePort(t *testing.T) {
	c := selfhost.Config{Components: []selfhost.Component{
		{Capability: "tunnel", TCPPort: edgeports.CarrierTCP, QUICPort: edgeports.CarrierQUIC},
		{Capability: "relay", TCPPort: edgeports.RelayWSS, QUICPort: edgeports.RelayQUIC},
	}}
	for _, test := range []struct {
		results map[string]string // "tcp 7272" -> detail; missing means connected
		want    []string
	}{
		{nil, []string{"ok   TCP 7272 (tunnel) is reachable", "ok   TCP 7274 (relay) is reachable", "ok   UDP 7274 (relay STUN) is reachable", "skip UDP 7273 (tunnel QUIC): the control plane does not send QUIC; make sure inbound UDP 7273 is allowed", "skip UDP 7275 (relay QUIC)"}},
		{map[string]string{"tcp 7272": "timeout"}, []string{"FIX  TCP 7272 (tunnel) is not reachable", "allow inbound TCP 7272 from anywhere"}},
		{map[string]string{"udp 7274": "timeout"}, []string{"allow inbound UDP 7274 from anywhere"}},
		{map[string]string{"udp 25000": "timeout"}, []string{"ok   test port 25000/tcp is reachable", "FIX  test port 25000/udp is not reachable", "and UDP "}},
		{map[string]string{"tcp 7274": "refused"}, []string{"FIX  TCP 7274 (relay) is not reachable", "connection refused", "run pbh status and check the relay service"}},
		{map[string]string{"tcp 7272": "unreachable"}, []string{"rejected by the network (unreachable)", "host firewall check above"}},
	} {
		deps, out := doctorFixture(t, "60000 65535", map[string]string{"nft list table inet " + edgeGuardTable: ""}, containers.PortProbe{}, nil)
		var probed []string
		deps.probe = func(_ context.Context, transport string, port int, nonce string) (containers.PortProbe, error) {
			key := transport + " " + strconv.Itoa(port)
			probed = append(probed, key)
			if (port == 25000) != (nonce != "") {
				t.Errorf("%s: nonce %q", key, nonce)
			}
			if detail, ok := test.results[key]; ok {
				return containers.PortProbe{Detail: detail}, nil
			}
			return containers.PortProbe{Reachable: true, Detail: "connected"}, nil
		}
		err := runDoctor(t.Context(), c, deps, out)
		if (err == nil) != (test.results == nil) {
			t.Errorf("%v: err %v\n%s", test.results, err, out)
		}
		for _, want := range test.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
		if got := strings.Join(probed, ","); got != "tcp 25000,udp 25000,tcp 7272,tcp 7274,udp 7274" {
			t.Errorf("probed %s", got)
		}
	}
}

func TestDoctorReportsRelayOnlyListenersAsSkipped(t *testing.T) {
	c := selfhost.Config{Components: []selfhost.Component{{Capability: "relay", TCPPort: 443, QUICPort: edgeports.RelayQUIC}}}
	deps, out := doctorFixture(t, "60000 65535", nil, containers.PortProbe{}, nil)
	deps.probe = func(context.Context, string, int, string) (containers.PortProbe, error) {
		t.Fatal("relay-only install probed")
		return containers.PortProbe{}, nil
	}
	if err := runDoctor(t.Context(), c, deps, out); err != nil {
		t.Fatalf("err %v\n%s", err, out)
	}
	for _, want := range []string{"does not serve tunnels", "skip TCP 443 (relay): the control plane probes only TCP 7272-7275", "skip UDP 443 (relay STUN): the control plane probes STUN only on UDP 7274", "skip UDP 7275 (relay QUIC): the control plane does not send QUIC"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// Doctor reports one line per filtering layer, and says so when nothing filters.
func TestDoctorReportsEveryFilteringLayer(t *testing.T) {
	const ruleset = "table inet mine {\n\tchain input {\n\t\ttype filter hook input priority filter; policy drop;\n\t}\n}\n"
	run := func(answers map[string]string) string {
		deps, out := doctorFixture(t, "60000 65535", answers, containers.PortProbe{Reachable: true, Detail: "connected"}, nil)
		_ = runDoctor(t.Context(), tunnelConfig(), deps, out)
		return out.String()
	}
	out := run(map[string]string{"iptables -S INPUT": "-P INPUT DROP\n", "nft list ruleset": ruleset})
	for _, want := range []string{"FIX  the iptables host firewall does not allow", "FIX  the nft host firewall does not allow"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if out := run(map[string]string{}); !strings.Contains(out, "ok   host firewall (none active) lets") {
		t.Errorf("no-firewall line missing:\n%s", out)
	}
}

func TestDoctorNamesTheRecordThatIsMissingOrLeadsElsewhere(t *testing.T) {
	records := map[string][]string{"api.example.test": {"203.0.113.7"}, "admin.example.test": {"198.51.100.9"}}
	lookup := func(_ context.Context, host string) ([]string, error) {
		if found := records[host]; found != nil {
			return found, nil
		}
		return nil, &net.DNSError{Name: host, IsNotFound: true}
	}
	var out strings.Builder
	hosts := []string{"api.example.test", "app.example.test", "admin.example.test"}
	if problems := checkNames(t.Context(), hosts, "203.0.113.7", true, lookup, &out); problems != 2 {
		t.Fatalf("%d problems: %s", problems, out.String())
	}
	for _, want := range []string{"ok   api.example.test leads to 203.0.113.7", "FIX  app.example.test has no DNS record", "FIX  admin.example.test leads to 198.51.100.9, not to this machine (203.0.113.7)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %s", want, out.String())
		}
	}
	if problems := checkNames(t.Context(), hosts[2:], "", true, lookup, io.Discard); problems != 0 {
		t.Error("a machine whose address is not known was judged by it")
	}
}
