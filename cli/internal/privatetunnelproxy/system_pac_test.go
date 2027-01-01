package privatetunnelproxy

import (
	"net/netip"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// The machine guard knows every statement the PAC can have, and sends what any user proxies to its own proxy.
func TestTheGuardTakesEveryPAC(t *testing.T) {
	selection := exitnode.Path(t.TempDir())
	if err := exitnode.Save(selection, exitnode.Selection{MachineID: "mch_exit", Alias: "exit", Workspace: "personal", Direct: []string{"api.example.test"}, SelectedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	rule := exitnode.NewRule(selection, func() ([]netip.Prefix, bool) {
		return []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8:1::/64")}, true
	}, nil)
	routes := []AccessRoute{{MatchType: AccessMatchExact, Hostname: "app.example.test"}, {MatchType: AccessMatchOneLabelWildcard, WildcardSuffix: "xn--bcher-kva.example.test"}}
	exit, err := renderPAC("127.0.0.1:17400", nil, lanroute.Routes{Exit: rule.PAC()})
	if err != nil {
		t.Fatal(err)
	}
	tunnels, err := renderPAC("127.0.0.1:17401", routes, lanroute.Routes{})
	if err != nil {
		t.Fatal(err)
	}
	all, err := renderPAC("127.0.0.1:17402", routes, lanroute.Routes{Exit: everythingToProxy})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		bodies []string
		want   string // for app.example.test, one of that wildcard, a public host, a local one, one of Paperboat's own
	}{
		{[]string{string(exit)}, "P P P D D"},
		{[]string{string(tunnels)}, "P P D D D"},
		{[]string{string(tunnels), string(exit)}, "P P P D D"},
		{[]string{string(all)}, "P P P P P"},
	} {
		pac := machineguard.SystemPAC(c.bodies)
		if strings.Contains(pac, ":1740") || strings.Count(pac, "function user") != len(c.bodies) {
			t.Fatalf("%s", pac)
		}
		node, err := exec.LookPath("node")
		if err != nil {
			continue
		}
		script := `
function isPlainHostName(h) { return h.indexOf('.') < 0; }
function dnsDomainIs(h, d) { return h.endsWith(d); }
function dnsDomainLevels(h) { return h.split('.').length - 1; }
function isInNet(h, net, mask) { var a = h.split('.'), n = net.split('.'), m = mask.split('.'); return a.every((x, i) => (x & m[i]) === (n[i] & m[i])); }
` + pac + `
process.stdout.write(['app.example.test', 'a.xn--bcher-kva.example.test', 'example.com', '203.0.113.9', 'api.example.test'].map(h => FindProxyForURL('https://x/', h)[0]).join(' '));`
		if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil || string(out) != c.want {
			t.Fatalf("%s, want %s (%v)\n%s", out, c.want, err, pac)
		}
	}
}
