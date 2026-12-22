package exitnode

import (
	"encoding/json"
	"net/netip"
	"os/exec"
	"strings"
	"testing"
)

// pacBuiltins are the standard PAC helpers the rules use. isInNet refuses a name so a rule that would resolve one
// fails the test instead.
const pacBuiltins = `
function isPlainHostName(h) { return h.indexOf('.') < 0; }
function dnsDomainIs(h, d) { return h.length >= d.length && h.substring(h.length - d.length) === d; }
function isInNet(h, net, mask) {
  if (!/^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/.test(h)) throw new Error('isInNet resolved a name: ' + h);
  var a = h.split('.'), n = net.split('.'), m = mask.split('.');
  for (var i = 0; i < 4; i++) if ((a[i] & m[i]) !== (n[i] & m[i])) return false;
  return true;
}
`

// TestPACRulesAgreeWithExcluded runs the PAC with node (when the host has it) over the hosts the Go matcher
// decides, so the browser and the proxy never disagree on what goes through the exit.
func TestPACRulesAgreeWithExcluded(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	interfaces := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	hosts := []string{
		"10.0.0.1", "100.64.0.1", "127.0.0.1", "169.254.169.254", "172.16.0.1", "192.168.1.1", "192.0.0.170", "240.0.0.1",
		"224.0.0.251", "255.255.255.255", "0.1.2.3", "203.0.113.7", "1.1.1.1", "8.8.8.8", "203.0.114.1", "100.128.0.0",
		"::1", "[::1]", "::", "::ffff:808:808", "::ffff:8.8.8.8", "64:ff9b::a00:1", "2002:a00:1::1", "fd12:3456::1",
		"fe80::1", "ff02::fb", "2606:4700::1111", "[2606:4700::1111]", "2001:db8:2::1",
		"localhost", "LOCALHOST.", "intranet", "intranet.", "printer.local", "printer.local.", "nas.lan", "db.internal",
		"router.home.arpa", "app.localhost", "example.test", "a.homelab.example.test", "A.HomeLab.Example.Test.",
		"127.1", "0x7f.0.0.1", "0177.0.0.1", "010.0.0.1", "300.1.1.1", "example.com", "www.example.com.", "notexample.test", "local.example.com",
	}
	rules := pacRules(interfaces, []string{"example.test"})
	encoded, _ := json.Marshal(hosts)
	script := pacBuiltins + "function FindProxyForURL(url, host) {\n  var proxy = 'PROXY 127.0.0.1:4567';\n" + rules + "}\n" +
		"var out = []; var hosts = " + string(encoded) + ";\n" +
		"for (var i = 0; i < hosts.length; i++) out.push(FindProxyForURL('https://x/', hosts[i]));\n" +
		"process.stdout.write(JSON.stringify(out));\n"
	output, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("PAC failed: %v\n%s", err, output)
	}
	var answers []string
	if err := json.Unmarshal(output, &answers); err != nil || len(answers) != len(hosts) {
		t.Fatalf("PAC output %q: %v", output, err)
	}
	for i, host := range hosts {
		want := "PROXY 127.0.0.1:4567"
		if Excluded(host, interfaces, []string{"example.test"}) {
			want = "DIRECT"
		}
		if answers[i] != want {
			t.Errorf("%q: PAC says %q, the matcher says %q", host, answers[i], want)
		}
		if strings.Contains(answers[i], ";") {
			t.Errorf("%q: PAC has a fallback: %q", host, answers[i])
		}
	}
}
