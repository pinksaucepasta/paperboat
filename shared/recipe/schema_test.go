package recipe

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/schemagen/schematest"
	"github.com/tailscale/hujson"
)

func TestSchemaIsDocumented(t *testing.T) {
	schematest.Documented(t, Schema)
	schematest.House(t, Schema)
}

// A duration pattern accepts exactly the durations ParseDuration accepts within its limits.
func TestDurationPatternMatchesTheParser(t *testing.T) {
	for _, c := range []struct {
		def      string
		from, to time.Duration
	}{
		{"durationExpires", time.Minute, MaxExpires},
		{"durationOffline", MinOffline, MaxOffline},
		{"durationLifetime", MinLifetime, MaxLifetime},
		{"durationTunnel", time.Minute, MaxLifetime},
	} {
		pattern := regexp.MustCompile(schemaDurationPattern(t, c.def))
		for _, unit := range []string{"m", "h", "d"} {
			for n := 0; n <= 100000; n++ {
				text := strconv.Itoa(n) + unit
				d, ok := ParseDuration(text)
				want := ok && d >= c.from && d <= c.to
				if pattern.MatchString(text) != want {
					t.Fatalf("%s in [%v, %v]: pattern %v, parser %v", text, c.from, c.to, !want, want)
				}
			}
		}
	}
}

// The schema refuses what Parse refuses, with the server's message, and accepts what it accepts.
func TestSchemaAgreesWithParse(t *testing.T) {
	valid := []string{
		`{}`,
		`{"$schema": "https://example.test/recipe.schema.json", "tags": ["ci", "a.b_c"], "expires": "365d", "max_machines": 20, // comment
		  "remove_after_offline": "30m", "machine_lifetime": "8h",
		  "reach": [{"dst": ["tag:ci"], "allow": ["exec", "files"]}, {"dst": ["machine:db"], "allow": ["private_access"], "ports": [5432, "8000-8100"]}],
		  "env": {"vaults": ["canary-env"], "shell": false}, "config": {"repository": "dotfiles", "on_conflict": "repository_wins"},
		  "tunnels": [{"name": "dash", "target": "8123", "ttl": "7d"}, {"target": "http://localhost:80", "access": "team"}, {"target": "3000", "ttl": "2h", "access": "private", "host_header": "localhost", "domain": "p.example.test", "allow": ["Ana@Example.test", "*@example.test"], "subdomain": "my-shop"}, {"target": "127.0.0.1:80", "access": "public"}],}`,
		`{"services": [{"target": "192.168.1.10", "name": "nas", "ports": [22, "443", "8000-8100", "53/udp"]}, {"target": "10.0.0.0/24"}, {"target": "3000", "name": "app"}], "exit_node": true}`,
	}
	invalid := []struct{ doc, want string }{
		{`{"tag": ["x"]}`, `unknown key "tag". Did you mean "tags"?`},
		{`{"tags": ["Bad Tag"]}`, `is not valid`},
		{`{"expires": "400d"}`, `expires must be at most 365d`},
		{`{"expires": "0m"}`, `expires must be a duration`},
		{`{"expires": 90}`, `expires must be a duration`},
		{`{"max_machines": 0}`, `max_machines must be a whole number`},
		{`{"max_machines": "20"}`, `max_machines must be a whole number`},
		{`{"remove_after_offline": "1m"}`, `remove_after_offline must be a duration`},
		{`{"machine_lifetime": "366d"}`, `machine_lifetime must be a duration`},
		{`{"reach": [{"dst": ["tag:ci"]}]}`, `a reach entry needs "allow"`},
		{`{"reach": [{"allow": ["exec"]}]}`, `a reach entry needs "dst"`},
		{`{"reach": [{"dst": ["tag:ci"], "allow": ["ssh"]}]}`, `allow has unknown action "ssh". Did you mean "managed_ssh"?`},
		{`{"reach": [{"dst": ["tag:ci"], "allow": ["exec"], "ports": [22]}]}`, `ports apply only when allow is exactly`},
		{`{"reach": [{"dst": ["tag:ci"], "allow": ["private_access"], "ports": [70000]}]}`, `ports is a list of ports or ranges`},
		{`{"env": {}}`, `"env" needs "vaults"`},
		{`{"env": {"vaults": ["Bad_Vault"]}}`, `is not valid`},
		{`{"env": {"vaults": ["a"], "shell": "yes"}}`, `shell must be true or false`},
		{`{"config": {}}`, `"config" needs "repository"`},
		{`{"config": {"repository": "a", "on_conflict": "machine_wins"}}`, `on_conflict is "ask" or "repository_wins"`},
		{`{"tunnels": [{"target": "80", "allow": []}]}`, `allow is a list of email addresses`},
		{`{"tunnels": [{"target": "80", "allow": "a@example.test"}]}`, `allow must be a list`},
		{`{"tunnels": [{"target": "80", "subdomain": "My_Shop"}]}`, `a subdomain is 3 to 63`},
		{`{"tunnel": [{"target": "80"}]}`, `unknown key "tunnel". Did you mean "tunnels"?`},
		{`{"tunnels": [{"port": 80}]}`, `unknown key "port". Write "target": "3000".`},
		{`{"tunnels": [{"target": "80", "private": true}]}`, `Write "access": "private".`},
		{`{"tunnels": [{"target": "80", "access": "anyone"}]}`, `access is "public" (anyone with the link)`},
		{`{"tunnels": [{"target": 80}]}`, `target must be a non-empty string`},
		{`{"tunnels": [{"target": "80", "ttl": "366d"}]}`, `ttl must be a duration`},
		{`{"tunnels": [{"target": "80", "duration": "2h"}]}`, `duration`},
		{`{"tunnels": [{}]}`, `a tunnel needs "target"`},
		{`{"tunnels": [{"target": "80", "name": "Bad Name"}]}`, `a tunnel name is lowercase letters`},
		{`{"tunnels": [{"target": "80", "extra": 1}]}`, `unknown key "extra"`},
		{`{"services": [{"name": "nas"}]}`, `a service needs "target"`},
		{`{"services": [{"target": "10.0.0.5", "name": "Bad Name"}]}`, `a service name is one lowercase DNS label`},
		{`{"exit_node": 1}`, `exit_node must be true or false`},
	}
	for _, doc := range valid {
		if problems := checkAgainstSchema(t, doc); problems != nil {
			t.Errorf("schema refuses a valid recipe: %v\n%s", problems, doc)
		}
		if _, err := Parse("ci.jsonc", []byte(doc)); err != nil {
			t.Errorf("Parse refuses the example: %v\n%s", err, doc)
		}
	}
	for _, c := range invalid {
		if problems := checkAgainstSchema(t, c.doc); problems == nil {
			t.Errorf("schema accepts %s, which the server refuses with %q", c.doc, c.want)
		}
		if _, err := Parse("ci.jsonc", []byte(c.doc)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: server says %v, want %q", c.doc, err, c.want)
		}
	}
}

// The schema's top-level examples are valid recipes.
func TestSchemaExamplesParse(t *testing.T) {
	var s struct{ Examples []json.RawMessage }
	if err := json.Unmarshal(Schema, &s); err != nil || len(s.Examples) == 0 {
		t.Fatal(err, len(s.Examples))
	}
	for _, e := range s.Examples {
		if _, err := Parse("x.jsonc", e); err != nil {
			t.Errorf("%s: %v", e, err)
		}
	}
}

func checkAgainstSchema(t *testing.T, doc string) []string {
	t.Helper()
	standard, err := hujson.Standardize([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return schematest.Validate(t, Schema, standard)
}

// schemaDurationPattern returns the pattern the generated schema carries for a duration def.
func schemaDurationPattern(t *testing.T, def string) string {
	t.Helper()
	var s struct {
		Defs map[string]struct {
			Pattern string `json:"pattern"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(Schema, &s); err != nil {
		t.Fatal(err)
	}
	pattern := s.Defs[def].Pattern
	if pattern == "" {
		t.Fatalf("schema has no duration pattern for %s", def)
	}
	return pattern
}
