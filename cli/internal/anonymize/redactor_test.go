package anonymize

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

const testServiceURL = "https://api.example.test"

// The kept domain is the build's API address's, label-anchored; a build with no domain keeps none.
func TestRedactorKeepsOnlyTheServiceDomain(t *testing.T) {
	const input = `{"a":"api.service.co.uk relay.eu.service.co.uk service.co.uk other.co.uk notservice.co.uk"}`
	for serviceURL, kept := range map[string][]string{
		"https://api.service.co.uk:8443/v1": {"api.service.co.uk relay.eu.service.co.uk service.co.uk "},
		"":                                  nil,
		"https://203.0.113.5":               nil,
		"http://localhost:8080":             nil,
	} {
		output := string(NewRedactor(serviceURL).JSON([]byte(input)))
		for _, want := range kept {
			if !strings.Contains(output, want) {
				t.Errorf("%q lost %q: %s", serviceURL, want, output)
			}
		}
		// Only a domain's last two labels are replaced, so "notservice." itself stays.
		for _, leaked := range []string{"other.co.uk", "notservice.co.uk"} {
			if strings.Contains(output, leaked) {
				t.Errorf("%q kept %q: %s", serviceURL, leaked, output)
			}
		}
		if kept == nil && strings.Contains(output, "service.co.uk") {
			t.Errorf("%q kept the service domain: %s", serviceURL, output)
		}
	}
}

func TestRedactorReplacesPersonalValuesAndKeepsWhatSupportNeeds(t *testing.T) {
	r := NewRedactor(testServiceURL)
	r.AddDomain("ssh.alice-home.example")
	input := `{"a":"peer 203.0.113.9 via 2a02:1234::7 ula fd12:3456::1 mac aa:bb:cc:dd:ee:ff","b":"lan 192.168.1.20 10.0.0.4 cgnat 100.64.0.7","c":"mail alice+pb@gmail.com and bob@example.test","d":"open https://nas.alice-home.example/x?q=1 now","e":"studio.alice-home.example","f":"api.example.test get.example.test relay.eu.example.test","at":"2026-11-30T01:02:03.5Z","n":7}` + "\n" +
		`{"a":"203.0.113.9","source_file":"serve.go","source_function":"main.(*owner).serve"}` + "\n"
	output := string(r.JSON([]byte(input)))
	for _, leaked := range []string{"203.0.113.9", "2a02:1234::7", "fd12:3456::1", "aa:bb:cc:dd:ee:ff", "alice", "gmail.com", "bob@"} {
		if strings.Contains(output, leaked) {
			t.Errorf("kept %q: %s", leaked, output)
		}
	}
	for _, kept := range []string{"192.168.1.20", "10.0.0.4", "100.64.0.7", "api.example.test get.example.test relay.eu.example.test", `"2026-11-30T01:02:03.5Z"`, `"n":7`, `"source_file":"serve.go"`, `"source_function":"main.(*owner).serve"`, "[REDACTED]", "02:00:00:00:00:01"} {
		if !strings.Contains(output, kept) {
			t.Errorf("lost %q: %s", kept, output)
		}
	}
	lines := strings.Split(strings.TrimSpace(output), "\n")
	var first, second map[string]any
	if len(lines) != 2 || json.Unmarshal([]byte(lines[0]), &first) != nil || json.Unmarshal([]byte(lines[1]), &second) != nil {
		t.Fatalf("output is not the same NDJSON: %s", output)
	}
	// One address, one placeholder, in every entry of the bundle.
	placeholder := second["a"].(string)
	if !strings.HasPrefix(placeholder, "198.51.100.") || !strings.Contains(first["a"].(string), placeholder) {
		t.Errorf("placeholders differ: %q in %q", placeholder, first["a"])
	}
	text := string(r.Text([]byte("goroutine 1 [running]:\n\tserve.go:42\n203.0.113.9 carol@example.org\n")))
	if want := "goroutine 1 [running]:\n\tserve.go:42\n" + placeholder + " [REDACTED]\n"; text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
}

// Event values and doctor reasons may name hosts nobody registered; code identifiers read like domains and stay.
func TestRedactorFindsBareDomainsOutsideCodeFields(t *testing.T) {
	input := `{"fields":{"relay_region":"nas.carol-lab.net","reason":"Cannot reach printer.carol-lab.net from build-box.local.","source_file":"serve.go","error_type":"net.OpError","error_chain":"fmt.wrapError:net.OpError","caller":"peer.dial","state":"terminal.v1"},"daemon_version":"1.4.0-rc.dev","code":"peer_ready","schema":"paperboat.diagnostic-bundle/v1"}`
	output := string(NewRedactor(testServiceURL).JSON([]byte(input)))
	for _, leaked := range []string{"carol-lab", "build-box.local"} {
		if strings.Contains(output, leaked) {
			t.Errorf("kept %q: %s", leaked, output)
		}
	}
	for _, kept := range []string{`"source_file":"serve.go"`, `"error_type":"net.OpError"`, `"error_chain":"fmt.wrapError:net.OpError"`, `"caller":"peer.dial"`, `"terminal.v1"`, `"1.4.0-rc.dev"`, `"code":"peer_ready"`, `"schema":"paperboat.diagnostic-bundle/v1"`, `"relay_region":"`} {
		if !strings.Contains(output, kept) {
			t.Errorf("lost %q: %s", kept, output)
		}
	}
	// Two hosts of one domain keep showing that they share it.
	suffix := regexp.MustCompile(`anon-[A-Za-z0-9]{5}\.domain`).FindAllString(output, -1)
	if len(suffix) != 3 || suffix[0] != suffix[1] {
		t.Errorf("placeholders=%v: %s", suffix, output)
	}
}

// Health titles, recovery steps and profiles may name a home directory or carry a token (review finding 1).
func TestRedactorRemovesHomePathsAndSecrets(t *testing.T) {
	r := NewRedactor(testServiceURL)
	input := `{"title":"fix permissions on /home/alice/.ssh/config","recovery":"run with Authorization: Bearer abcDEF123456789.xyz","win":"C:\\Users\\alice\\AppData","mac":"/Users/alice/Library"}`
	output := string(r.JSON([]byte(input)))
	text := string(r.Text([]byte("open /home/alice/.config/x failed: Bearer abcDEF123456789.xyz\n")))
	for _, out := range []string{output, text} {
		for _, leaked := range []string{"alice", "abcDEF123456789"} {
			if strings.Contains(out, leaked) {
				t.Errorf("kept %q: %s", leaked, out)
			}
		}
	}
	if !strings.Contains(output, `"title":"fix permissions on [REDACTED]"`) {
		t.Errorf("title: %s", output)
	}
}

// An error chain carries the error's message, whose host names go; its Go type names stay (review finding 2).
func TestRedactorReplacesDomainsInErrorChain(t *testing.T) {
	input := `{"error_chain":"*net.OpError:*net.DNSError: dial tcp: lookup nas.home.lan: no such host (serve.go)","error_type":"net.OpError"}`
	output := string(NewRedactor(testServiceURL).JSON([]byte(input)))
	if strings.Contains(output, "nas.home.lan") {
		t.Errorf("kept host: %s", output)
	}
	for _, kept := range []string{"*net.OpError:*net.DNSError: dial tcp: lookup ", "serve.go", `"error_type":"net.OpError"`} {
		if !strings.Contains(output, kept) {
			t.Errorf("lost %q: %s", kept, output)
		}
	}
}

// A bare peer alias has none of the characters of an address and is still renamed in every string (review finding 3).
func TestRedactorRenamesPeersInEveryString(t *testing.T) {
	r := NewRedactor(testServiceURL)
	r.RenamePeers(func(s string) string { return strings.ReplaceAll(s, "studio", "machine-1") })
	output := string(r.JSON([]byte(`{"peer":"studio","reason":"no path to studio","code":"studio"}` + "\n")))
	if want := `{"peer":"machine-1","reason":"no path to machine-1","code":"studio"}` + "\n"; output != want {
		t.Errorf("got %s want %s", output, want)
	}
}

// A string the decoder refuses is not copied out as it is (review finding 4).
func TestRedactorRefusesUndecodableString(t *testing.T) {
	output := string(NewRedactor(testServiceURL).JSON([]byte(`{"a":"bad \x escape alice"}`)))
	if strings.Contains(output, "alice") || !strings.Contains(output, `"[REDACTED]"`) {
		t.Errorf("got %s", output)
	}
}

// An SSH ending can be one label, which does not read as a domain: it is hidden once known, and only as that name.
func TestRedactorHidesAKnownSingleLabelDomain(t *testing.T) {
	r := NewRedactor(testServiceURL)
	r.AddDomain("aliceboat")
	r.AddDomain("alice-box.test")
	const text = "ssh me@nas.box.aliceboat. Box.AliceBoat: refused, box.alice-box.test, aliceboat.dev and aliceboats stay"
	for name, output := range map[string]string{"text": string(r.Text([]byte(text))), "json": string(r.JSON([]byte(`{"reason":"` + text + `"}`)))} {
		lower := strings.ToLower(output)
		if strings.Contains(lower, "box.aliceboat") || strings.Contains(lower, "alice-box") || !strings.Contains(lower, "aliceboats stay") {
			t.Errorf("%s: %s", name, output)
		}
	}
}
