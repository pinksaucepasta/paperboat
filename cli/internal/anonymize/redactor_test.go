package anonymize

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func TestRedactorReplacesPersonalValuesAndKeepsWhatSupportNeeds(t *testing.T) {
	r := NewRedactor()
	r.AddDomain("ssh.alice-home.example")
	input := `{"a":"peer 203.0.113.9 via 2a02:1234::7 ula fd12:3456::1 mac aa:bb:cc:dd:ee:ff","b":"lan 192.168.1.20 10.0.0.4 cgnat 100.64.0.7","c":"mail alice+pb@gmail.com and bob@pprbt.dev","d":"open https://nas.alice-home.example/x?q=1 now","e":"studio.alice-home.example","f":"api.pprbt.dev get.pprbt.dev app.paperboat.cloud","at":"2026-11-30T01:02:03.5Z","n":7}` + "\n" +
		`{"a":"203.0.113.9","source_file":"serve.go","source_function":"main.(*owner).serve"}` + "\n"
	output := string(r.JSON([]byte(input)))
	for _, leaked := range []string{"203.0.113.9", "2a02:1234::7", "fd12:3456::1", "aa:bb:cc:dd:ee:ff", "alice", "gmail.com", "bob@"} {
		if strings.Contains(output, leaked) {
			t.Errorf("kept %q: %s", leaked, output)
		}
	}
	for _, kept := range []string{"192.168.1.20", "10.0.0.4", "100.64.0.7", "api.pprbt.dev get.pprbt.dev app.paperboat.cloud", `"2026-11-30T01:02:03.5Z"`, `"n":7`, `"source_file":"serve.go"`, `"source_function":"main.(*owner).serve"`, "[REDACTED]", "02:00:00:00:00:01"} {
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
	output := string(NewRedactor().JSON([]byte(input)))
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
