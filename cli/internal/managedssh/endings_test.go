//go:build darwin || linux || windows

package managedssh

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

// The fragment names a machine once under every ending, and only pb's own rendering of exactly these endings parses.
func TestOwnedOpenSSHNamesEveryEndingOnce(t *testing.T) {
	rendered, err := formatOwnedOpenSSH(threeEndings, lanFragment())
	if err != nil {
		t.Fatal(err)
	}
	text := string(rendered)
	for _, want := range []string{
		"Host box.box.test box.exampleboat box.machines.example.test\n    Port 22\n",
		`Match host box.box.test,box.exampleboat,box.machines.example.test user "deploy"`,
		"__ssh-certificate --host box.machines.example.test\"",
		"Host *.*.box.test *.*.exampleboat *.*.machines.example.test\n",
		"Host *.box.test *.exampleboat *.machines.example.test !*.*.box.test !*.*.exampleboat !*.*.machines.example.test\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("fragment lacks %q:\n%s", want, text)
		}
	}
	if parsed, ok := parseOwnedOpenSSH(rendered, threeEndings); !ok || len(parsed.Targets) != 1 || parsed.Targets[0].Alias != "box" || parsed.LANKnownHostsCommand != "pb-lan-known %K" {
		t.Fatalf("the fragment must parse back: ok=%v %+v", ok, parsed)
	}
	for name, edited := range map[string]string{
		"an ending added to a machine": strings.Replace(text, "Host box.box.test ", "Host box.box.test box.evil.test ", 1),
		"an ending added to the rules": strings.Replace(text, "Host *.box.test ", "Host *.box.test * ", 1),
		"another machine in the match": strings.Replace(text, "Match host box.box.test,", "Match host box.box.test,*,", 1),
		"an option added":              strings.Replace(text, "    Port 22\n", "    Port 22\n    ForwardAgent yes\n", 1),
	} {
		if _, ok := parseOwnedOpenSSH([]byte(edited), threeEndings); ok {
			t.Errorf("%s: parsed as pb's own", name)
		}
	}
	for name, other := range map[string][]string{"fewer": {testAliasDomain}, "another order": {"exampleboat", "box.test", testAliasDomain}} {
		if _, ok := parseOwnedOpenSSH(rendered, mustEndings(other...)); ok {
			t.Errorf("%s endings: the fragment parsed", name)
		}
	}
}

// An ending the user's own configuration routes is theirs; settings that only add to pb's leave it in place.
func TestUsableEndingsLeavesTheUsersOwnHostsAlone(t *testing.T) {
	all := threeEndings.All()
	for name, test := range map[string]struct {
		main string
		want []string
	}{
		"empty":                       {"", all},
		"own settings compose":        {"Host *.exampleboat\n  User me\n  ForwardAgent yes\n", all},
		"another domain":              {"Host *.other.test nas\n  HostName 10.0.0.4\n  ProxyJump bastion\n", all},
		"every host":                  {"Host *\n  ProxyJump bastion\n  HostName %h\n", all},
		"commented":                   {"#Host *.exampleboat\n#  HostName 10.0.0.4\n", all},
		"own proxy":                   {"Host *.exampleboat\n  ProxyCommand nc %h %p\n", []string{"box.test", testAliasDomain}},
		"one own host, upper case":    {"host=NAS.ExampleBoat\n\tHOSTNAME = 10.0.0.4\n", []string{"box.test", testAliasDomain}},
		"quoted, CRLF":                {"Host x \"*.box.test\"\r\n  ProxyJump bastion\r\n", []string{"exampleboat", testAliasDomain}},
		"match":                       {"Match originalhost a,*.exampleboat\n  ProxyCommand none\n", []string{"box.test", testAliasDomain}},
		"wider pattern":               {"Host *.test\n  KnownHostsCommand /bin/true\n", []string{"exampleboat", testAliasDomain}},
		"excluded only":               {"Host other !x.exampleboat\n  HostName 10.0.0.4\n", all},
		"the next block is unrelated": {"Host *.exampleboat\n  User me\nHost other\n  HostName 10.0.0.4\n", all},
		"the canonical one stays":     {"Host *." + testAliasDomain + "\n  HostName 10.0.0.4\n", all},
	} {
		if got := usableEndings([]byte(test.main), threeEndings).All(); !slices.Equal(got, test.want) {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}

func knownHostsKey(t *testing.T) (line, blob string) {
	line = authorizedPublicLine(t)
	return line, strings.Fields(line)[1]
}

// A LAN host's key accepted under one ending is the same host under the others, and only that host.
func TestLANKnownHostsCarryAnAcceptedKeyToTheOtherEndings(t *testing.T) {
	line, blob := knownHostsKey(t)
	other, otherBlob := knownHostsKey(t)
	hashed := func(name string) string {
		mac := hmac.New(sha1.New, []byte("salt-salt-salt-salt!"))
		mac.Write([]byte(name))
		return "|1|" + base64.StdEncoding.EncodeToString([]byte("salt-salt-salt-salt!")) + "|" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	const typed = "nas.box.exampleboat"
	for name, test := range map[string]struct {
		file, name, typed, offered string
		port                       uint16
		want, changed              string
	}{
		"plain":              {file: "nas.box.box.test " + line + "\n", offered: blob, want: typed + " " + line + "\n"},
		"among other lines":  {file: "# mine\n\nbroken line\nx.test,nas.box.box.test " + line + " comment\n", offered: blob, want: typed + " " + line + "\n"},
		"ordering":           {file: "nas.box.box.test " + line + "\n", offered: "NONE", want: typed + " " + line + "\n"},
		"hashed":             {file: hashed("nas.box."+testAliasDomain) + " " + line + "\n", offered: blob, want: typed + " " + line + "\n"},
		"port":               {file: "[nas.box.box.test]:2222 " + line + "\n", port: 2222, offered: blob, want: "[" + typed + "]:2222 " + line + "\n"},
		"another port":       {file: "[nas.box.box.test]:2222 " + line + "\n", offered: blob},
		"another service":    {file: "files.box.box.test " + line + "\n", offered: blob},
		"another machine":    {file: "nas.other.box.test " + line + "\n", offered: blob},
		"another domain":     {file: "nas.box.evil.test " + line + "\n", offered: blob},
		"own entry wins":     {file: "nas.box.box.test " + line + "\n" + typed + " " + other + "\n", offered: blob},
		"the user's pattern": {file: "*.box.test " + line + "\n", offered: blob},
		"changed":            {file: "nas.box.box.test " + line + "\n", offered: otherBlob, want: typed + " " + line + "\n", changed: "nas.box.box.test"},
		"old and new":        {file: "nas.box.box.test " + line + "\nnas.box.box.test " + other + "\n", offered: otherBlob, want: typed + " " + line + "\n" + typed + " " + other + "\n"},
		"revoked stays so":   {file: "@revoked nas.box.box.test " + line + "\n", offered: blob, want: "@revoked " + typed + " " + line + "\n"},
		"hostile offered":    {file: "nas.box.box.test " + line + "\n", offered: "\x1b]0;x\x07", want: typed + " " + line + "\n"},
		"no file":            {offered: blob},
	} {
		home := t.TempDir()
		if test.file != "" {
			if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(test.file), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if test.port == 0 {
			test.port = 22
		}
		got, changed, err := LANKnownHosts([]string{filepath.Join(home, ".ssh", "known_hosts"), filepath.Join(home, ".ssh", "known_hosts2")}, "nas.box", strings.ToUpper(typed), test.port, threeEndings, test.offered)
		if err != nil || string(got) != test.want || changed != test.changed {
			t.Errorf("%s: %q changed=%q err=%v, want %q changed=%q", name, got, changed, err, test.want, test.changed)
		}
	}
}

func TestEveryEndingParsesToTheSameTarget(t *testing.T) {
	for _, ending := range threeEndings.All() {
		if alias, err := ParseAliasHost("Box."+ending, threeEndings); err != nil || alias != "box" {
			t.Errorf("%s: alias %q %v", ending, alias, err)
		}
		if target, user, err := ParseMachineReference("me@Box."+ending, threeEndings); err != nil || target != "box" || user != "me" {
			t.Errorf("%s: reference %q %q %v", ending, target, user, err)
		}
		for _, service := range []string{"nas", "192.168.1.50"} {
			if got, machine, err := ParseServiceHost(service+".box."+ending, threeEndings); err != nil || got != service || machine != "box" {
				t.Errorf("%s: service %q %q %v", ending, got, machine, err)
			}
		}
	}
	for _, host := range []string{"box.test", "box.evil.test", "box.box.test.evil.test", "boxexampleboat", "exampleboat", "box.example.test", "bo_x.exampleboat", "-oProxyCommand=x.exampleboat", "$(id).box.test"} {
		if alias, err := ParseAliasHost(host, threeEndings); err == nil {
			t.Errorf("%q parsed as machine %q", host, alias)
		}
	}
}

// The workspace's own domain names its machines one by one: `ssh www.<own domain>` stays the user's own host.
func TestOwnedOpenSSHNamesMachinesUnderTheOwnDomainOneByOne(t *testing.T) {
	names := threeEndings.WithDomains([]sshnames.Domain{{Name: "home.example.org", Machines: []string{"box", "printer"}}})
	rendered, err := formatOwnedOpenSSH(names, lanFragment())
	if err != nil {
		t.Fatal(err)
	}
	text := string(rendered)
	for _, want := range []string{
		"Host box.home.example.org box.box.test ",
		`Match host box.home.example.org,box.box.test,`,
		"Host *.*.box.test *.*.exampleboat *.*.machines.example.test *.box.home.example.org *.printer.home.example.org\n",
		"*.machines.example.test box.home.example.org printer.home.example.org !*.*.box.test ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("fragment lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, " *.home.example.org") || strings.Contains(text, "*.*.home.example.org") {
		t.Errorf("a rule for every name under the own domain:\n%s", text)
	}
	if parsed, ok := parseOwnedOpenSSH(rendered, names); !ok || len(parsed.Targets) != 1 || parsed.Targets[0].Alias != "box" {
		t.Fatalf("the fragment must parse back: ok=%v %+v", ok, parsed)
	}
	if _, ok := parseOwnedOpenSSH(rendered, threeEndings); ok {
		t.Error("the fragment parsed without the own domain")
	}
	if left := usableEndings([]byte("Host git.home.example.org\n  HostName 10.0.0.4\n"), names); left.ShownDomain() != "machines.example.test" {
		t.Error("the user routes a host under the domain, and pb still takes it")
	}
}
