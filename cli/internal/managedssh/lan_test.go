package managedssh

import (
	"errors"
	"strings"
	"testing"
)

func TestParseServiceHostTakesExactlyServiceAndMachineLabels(t *testing.T) {
	service, machine, err := ParseServiceHost(" Web.Box.machines.example.test ", testEndings)
	if err != nil || service != "web" || machine != "box" {
		t.Fatalf("got %q %q %v", service, machine, err)
	}
	for host, want := range map[string]string{"192.168.1.50.box.machines.example.test": "192.168.1.50", "FD00-0000-0000-0000-0000-0000-0000-0050.box.machines.example.test": "fd00-0000-0000-0000-0000-0000-0000-0050"} {
		if service, machine, err := ParseServiceHost(host, testEndings); err != nil || service != want || machine != "box" {
			t.Errorf("%s: got %q %q %v", host, service, machine, err)
		}
	}
	for _, host := range []string{
		"192.168.1.box.machines.example.test", // half an address
		"192.168.1.50.machines.example.test",  // no machine
		"box.machines.example.test",           // a machine, not a service
		"a.web.box.machines.example.test",     // three labels
		"22.box.machines.example.test",        // a numeric label is a raw port
		"-web.box.machines.example.test",      // not a label
		"web_x.box.machines.example.test",     // not a label
		"web..machines.example.test",          // empty machine label
		"web.box.other.example.test",          // another domain
		"web.box.machines.example.test.evil",  // suffix only
		"192.168.1.5",
		"",
	} {
		if _, _, err := ParseServiceHost(host, testEndings); !errors.Is(err, ErrServiceHostInvalid) {
			t.Errorf("%q: got %v, want ErrServiceHostInvalid", host, err)
		}
	}
}

func lanFragment() ownedOpenSSH {
	return ownedOpenSSH{
		Agent: "/run/pb/agent.sock", Identity: "/home/u/.ssh/pb.pub", ProxyCommand: `"/usr/local/bin/pb" __ssh-proxy --host %h --port %p --user "%r"`, KnownHostsCommand: "/bin/cat /run/pb/known", LANKnownHostsCommand: "pb-lan-known %K", CertificateCommand: "'/usr/local/bin/pb'",
		Targets: []OpenSSHAliasTarget{{Alias: "box", User: "deploy", Port: 22}},
	}
}

func TestOwnedOpenSSHRoutesLANHostsToTheProxy(t *testing.T) {
	owned := lanFragment()
	owned.ShortHosts = []string{"nas"}
	rendered, err := formatOwnedOpenSSH(testEndings, owned)
	if err != nil {
		t.Fatal(err)
	}
	proxy := `    ProxyCommand "/usr/local/bin/pb" __ssh-proxy --host %h --port %p --user "%r"` + "\n"
	want := "Host *.*.machines.example.test\n" + proxy + "    KnownHostsCommand pb-lan-known %K\n" +
		"Host nas.machines.example.test\n" + strings.TrimSuffix(proxy, "\n") + " --service\n    KnownHostsCommand pb-lan-known %K --service\n" +
		"Host *.machines.example.test !*.*.machines.example.test !nas.machines.example.test\n" + proxy +
		"    KnownHostsCommand /bin/cat /run/pb/known\n"
	if !strings.Contains(string(rendered), want) {
		t.Fatalf("fragment lacks the LAN block:\n%s", rendered)
	}
	if parsed, ok := parseOwnedOpenSSH(rendered, testEndings); !ok || len(parsed.Targets) != 1 || len(parsed.ShortHosts) != 1 || parsed.ShortHosts[0] != "nas" {
		t.Fatalf("the fragment must parse back: ok=%v %+v", ok, parsed)
	}
	// A machine's name as a LAN host would take its pinned keys away; a number is a port.
	for _, name := range []string{"box", "BOX", "22", "a.b", ""} {
		owned := lanFragment()
		owned.ShortHosts = []string{name}
		if rendered, err := formatOwnedOpenSSH(testEndings, owned); err == nil {
			t.Errorf("%q written as a LAN host:\n%s", name, rendered)
		}
	}
}
