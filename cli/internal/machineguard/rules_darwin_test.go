//go:build darwin

package machineguard

import (
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// TestDarwinRulesLetAnyUIDReachTheRoutedGateway: the routed gateway accepts every uid (attribution then refuses
// users without a daemon with the refusal page, F23-02); a machine address stays limited to its owner's uid.
func TestDarwinRulesLetAnyUIDReachTheRoutedGateway(t *testing.T) {
	rules, err := darwinRules(t.Context(), []*guardedLease{
		{ip: splitdns.BrowserGatewayIP, port: 443, uid: "501"},
		{ip: "127.100.1.4", port: 18765, uid: "502"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"pass out quick on lo0 inet proto tcp from any to " + splitdns.BrowserGatewayIP + " port 443 no state",
		"pass in quick on lo0 inet proto tcp from " + splitdns.BrowserGatewayIP + " port 443 to any no state",
		"pass out quick on lo0 inet proto tcp from any to 127.100.1.4 port 18765 user 502 no state",
		"pass in quick on lo0 inet proto tcp from any to " + redirectListenIP + " port 443 user 0 flags S/SA keep state",
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("rules lack %q:\n%s", want, rules)
		}
	}
	if strings.Contains(rules, splitdns.BrowserGatewayIP+" port 443 user 501") {
		t.Fatalf("the routed gateway is still limited to its first user:\n%s", rules)
	}
}

// A machine port listens on a high port of the one address on lo0, so the machine address needs no alias and a program can
// still bind 0.0.0.0 on the same port: rdr sends ip:port
// there (translation before filter rules) and the broker's rules name the high port pf sees after the rewrite.
func TestDarwinRulesRedirectAMachinePortToTheListenAddress(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	high := listener.Addr().(*net.TCPAddr).Port
	rules, err := darwinRules(t.Context(), []*guardedLease{{ip: "127.100.1.4", port: 8080, uid: "502", listener: listener}})
	if err != nil {
		t.Fatal(err)
	}
	rdr := fmt.Sprintf("rdr on lo0 inet proto tcp from any to 127.100.1.4 port 8080 -> "+redirectListenIP+" port %d\n", high)
	for _, want := range []string{
		rdr,
		"pass out quick on lo0 inet proto tcp from any to 127.100.1.4 port 8080 user 502 no state",
		fmt.Sprintf("pass in quick on lo0 inet proto tcp from any to "+redirectListenIP+" port %d user 0 flags S/SA keep state", high),
		fmt.Sprintf("pass out quick on lo0 inet proto tcp from "+redirectListenIP+" port %d to any user 0 no state", high),
		"pass in quick on lo0 inet proto tcp from 127.100.1.4 port 8080 to any user 502 no state",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("rules lack %q:\n%s", want, rules)
		}
	}
	if strings.Index(rules, rdr) > strings.Index(rules, "block ") { // pfctl refuses translation rules after filter rules
		t.Errorf("translation rules must come before filter rules:\n%s", rules)
	}
}

// L9 D1: the fail-closed anchor (no lease: paperboatd start, orderly stop, before an exec in place) holds only the
// block lines for the loopback prefixes and the empty managed SSH anchor, never rdr or pass, and is never empty.
func TestDarwinFailClosedAnchorIsBlockOnly(t *testing.T) {
	rules, err := darwinRules(t.Context(), nil, "127.100.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rules, "rdr ") || strings.Contains(rules, "pass ") || !strings.Contains(rules, "block drop quick on ! lo0 inet from any to 127.100.0.0/16") {
		t.Fatalf("fail-closed anchor:\n%s", rules)
	}
	for _, line := range strings.Split(strings.TrimSpace(rules), "\n") {
		if !strings.HasPrefix(line, "block drop ") && line != `nat-anchor "ssh" on lo0 inet proto tcp from 127.0.0.1 to 127.0.0.1` {
			t.Fatalf("non-block line in the fail-closed anchor: %q", line)
		}
	}
}

// A UDP port has the same rules in its own protocol; its state lasts as long as our flows, not PF's 60 s.
func TestDarwinRulesForAUDPPort(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	high := conn.LocalAddr().(*net.UDPAddr).Port
	rules, err := darwinRules(t.Context(), []*guardedLease{{ip: "127.100.1.4", port: 53, uid: "502", udp: true, listener: &udpSocket{UDPConn: conn}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("rdr on lo0 inet proto udp from any to 127.100.1.4 port 53 -> "+redirectListenIP+" port %d\n", high),
		"pass out quick on lo0 inet proto udp from any to 127.100.1.4 port 53 user 502 no state\n",
		fmt.Sprintf("pass in quick on lo0 inet proto udp from any to "+redirectListenIP+" port %d user 0 keep state (udp.multiple 300)\n", high),
		fmt.Sprintf("pass out quick on lo0 inet proto udp from "+redirectListenIP+" port %d to any user 0 no state\n", high),
		"pass in quick on lo0 inet proto udp from 127.100.1.4 port 53 to any user 502 no state\n",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("rules lack %q:\n%s", want, rules)
		}
	}
}
