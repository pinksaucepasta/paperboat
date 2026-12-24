package edgeports

import (
	"strings"
	"testing"
)

func TestRangesAreValidAndDisjoint(t *testing.T) {
	if err := Check(); err != nil {
		t.Fatal(err)
	}
}

func TestPublicTCPBounds(t *testing.T) {
	for port, want := range map[int]bool{PublicTCPMin - 1: false, PublicTCPMin: true, 24443: true, PublicTCPMax: true, PublicTCPMax + 1: false, 443: false} {
		if PublicTCP(port) != want {
			t.Errorf("PublicTCP(%d) = %v, want %v", port, !want, want)
		}
	}
}

func TestNodePortsAreDistinctAndClearOfThePublicRange(t *testing.T) {
	seen := map[int]bool{}
	for _, p := range []int{CarrierTCP, CarrierQUIC, RelayWSS, RelayQUIC, RelayTunnel, Claim, EdgeHealth, EdgePrivateHTTPS, RelayHealth} {
		if p < 1024 || p >= PublicTCPMin || seen[p] {
			t.Fatalf("node port %d is privileged, inside the public range or repeated", p)
		}
		seen[p] = true
	}
}

func TestInboundRulesPerRole(t *testing.T) {
	text := func(rules []Rule) string {
		var s []string
		for _, r := range rules {
			s = append(s, r.Protocol+" "+r.Ports)
		}
		return strings.Join(s, ", ")
	}
	for role, want := range map[string]string{
		"relay":  "tcp 7277, tcp 443, udp 443, udp 7275",
		"tunnel": "tcp 7277, tcp 443, udp 443, tcp 80, tcp 7272, udp 7273, tcp 10000-59999, udp 10000-59999",
		"both":   "tcp 7277, tcp 7274, udp 7274, udp 7275, tcp 443, udp 443, tcp 80, tcp 7272, udp 7273, tcp 10000-59999, udp 10000-59999",
	} {
		if got := text(InboundRules(role, Claim)); got != want {
			t.Errorf("%s: %s, want %s", role, got, want)
		}
	}
}

// pbh opens a server's host firewall by InboundRules, so everything the console lists as needed must be in it.
func TestInboundRulesOpenEveryServerPort(t *testing.T) {
	open := map[Rule]bool{}
	for _, r := range InboundRules("both", Claim) {
		open[r] = true
	}
	for _, runs := range [][2]bool{{true, true}, {true, false}, {false, true}} {
		seen := map[Rule]bool{}
		for _, use := range ServerPorts(runs[0], runs[1]) {
			if !open[use.Rule] || seen[use.Rule] || use.Use == "" {
				t.Errorf("%v: %+v is not opened by pbh, listed twice or says nothing", runs, use)
			}
			seen[use.Rule] = true
		}
	}
}

func TestCheckRouteDomains(t *testing.T) {
	for _, tc := range []struct {
		preview, tunnel, runtime string
		ok                       bool
	}{
		{"d.example.test", "d.example.test", "r.example.test", true}, // preview and tunnel may be the same domain
		{"p.example.test", "t.example.test", "r.example.test", true}, // siblings
		{"", "", "", true}, // nothing configured
		{"d.example.test", "d.example.test", "runtime.d.example.test", false}, // the server's single-domain derivation
		{"d.example.test", "d.example.test", "d.example.test", false},
		{"d.example.test", "d.example.test", "example.test", false},             // runtime above
		{"a.example.test", "x.a.example.test", "r.example.test", false},         // tunnel inside preview
		{"D.example.test", "D.example.test", "runtime.d.example.test", false},   // case does not hide an overlap
		{"d.example.test.", "d.example.test.", "runtime.d.example.test", false}, // nor a trailing dot
		{"xexample.test", "xexample.test", "example.test", true},                // a suffix of the text is not a parent domain
	} {
		err := CheckRouteDomains(tc.preview, tc.tunnel, tc.runtime)
		if (err == nil) != tc.ok {
			t.Errorf("%+v: err=%v", tc, err)
		}
		if err != nil && !strings.Contains(err.Error(), "must not overlap") {
			t.Errorf("%+v: unclear message %q", tc, err)
		}
	}
}
