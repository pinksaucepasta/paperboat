package recipe

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
)

func TestParseExamples(t *testing.T) {
	ci := `// CI runner
{
  "tags": ["ci"],
  "max_machines": 20,
  "remove_after_offline": "30m",
  "env": {"vaults": ["canary-env"]},
  "tunnels": [{"target": "3000", "ttl": "2h"},], // trailing comma
}`
	r, err := Parse("ci.jsonc", []byte(ci))
	if err != nil {
		t.Fatal(err)
	}
	if r.Expires != "90d" || r.MaxMachines != 20 || r.Env == nil || !r.Env.Shell || r.Tunnels[0].TTL != "2h" || r.OfflineAfter().Minutes() != 30 {
		t.Fatalf("recipe = %+v", r)
	}
	again, err := Parse("ci.jsonc", r.Canonical())
	if err != nil || string(again.Canonical()) != string(r.Canonical()) {
		t.Fatalf("canonical round trip: %v\n%s\n%s", err, r.Canonical(), again.Canonical())
	}
	agent := `{
  "$schema": "https://example.test/recipe.schema.json",
  "max_machines": 1,
  "remove_after_offline": "10m",
  "machine_lifetime": "8h",
  "reach": [{"dst": ["tag:ci"], "allow": ["exec", "managed_ssh", "files"]}],
  "tunnels": [{"target": "8123", "access": "private"}]
}`
	if r, err := Parse("agent.jsonc", []byte(agent)); err != nil || len(r.Reach) != 1 || r.Lifetime().Hours() != 8 || r.Tunnels[0].Target != "8123" || r.Tunnels[0].Access != "private" {
		t.Fatalf("agent = %+v, %v", r, err)
	}
}

// Parse reads the caller's bytes without changing them (the CLI sends the file as it was written).
func TestParseLeavesTheSourceAlone(t *testing.T) {
	src := []byte("// CI\n{\"tags\": [\"ci\",], /* c */}\n")
	before := string(src)
	if _, err := Parse("ci.jsonc", src); err != nil || string(src) != before {
		t.Fatalf("err=%v source now %q", err, src)
	}
}

func TestParseErrors(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"{\"tags\": [\"ci\"],\n\"max_machines\":\n}", `ci.jsonc:3:1:`},
		{"{\"tags\": [\"ci\"],\n\n  \"tag\": [\"x\"]}", `ci.jsonc:3:3: unknown key "tag". Did you mean "tags"?`},
		{"{\"envs\": {\"vaults\": [\"a\"]}}", `ci.jsonc:1:2: unknown key "envs". Did you mean "env"?`},
		{"{\"tags\": [],\n\"max_machines\": \"20\"}", `ci.jsonc:2:17: max_machines must be a whole number, like "max_machines": 20.`},
		{"{\"remove_after_offline\": \"1m\"}", `ci.jsonc:1:26: remove_after_offline must be a duration like "30m", "12h" or "7d" (5m to 30d).`},
		{"{\"expires\": \"400d\"}", `ci.jsonc:1:2: expires must be at most 365d. Rotate the recipe to extend it.`},
		{"{\"tunnels\": [{\"ttl\": \"2h\"}]}", `ci.jsonc:1:14: a tunnel needs "target": a port, a host and port, or an address, like "target": "3000".`},
		{"{\"tunnel\": [{\"target\": \"3000\"}]}", `ci.jsonc:1:2: unknown key "tunnel". Did you mean "tunnels"?`},
		{"{\"tunnels\": [{\"port\": 3000}]}", `ci.jsonc:1:15: unknown key "port". Write "target": "3000".`},
		{"{\"tunnels\": [{\"from\": \"http://localhost:3000\"}]}", `unknown key "from". Write "target": "http://localhost:3000".`},
		{"{\"tunnels\": [{\"target\": \"3000\", \"private\": true}]}", `unknown key "private". Write "access": "private".`},
		{"{\"tunnels\": [{\"target\": \"3000\", \"team\": true}]}", `unknown key "team". Write "access": "team".`},
		{"{\"tunnels\": [{\"target\": 3000}]}", `ci.jsonc:1:25: target must be a non-empty string in quotes.`},
		{"{\"reach\": [{\"dst\": [\"tag:ci\"],\n\"allow\": [\"ssh\"]}]}", `ci.jsonc:2:10: allow has unknown action "ssh". Did you mean "managed_ssh"? Actions: pb policy schema`},
		{`{"env": {"shell": false}}`, `"env" needs "vaults"`},
		{`{"reach": [{"dst": ["tag:ci"], "allow": ["exec"], "ports": [22]}]}`, `ports apply only when allow is exactly`},
		{`{"tags": ["a"], "tags": ["b"]}`, `ci.jsonc:1:17: "tags" appears more than once.`},
		{`{"$schema": 1}`, `"$schema" must be a string`},
		{`{"tags": ["a"]`, `ci.jsonc:1:15:`},
		{`[]`, `a recipe is a JSON object`},
	} {
		_, err := Parse("ci.jsonc", []byte(c.src))
		var errs Errors
		if !errors.As(err, &errs) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v, want %q", c.src, err, c.want)
		}
	}
	if _, err := NameFromFile("CI.jsonc"); err == nil {
		t.Fatal("uppercase name accepted")
	}
	if _, err := NameFromFile("ci.toml"); err == nil || !strings.Contains(err.Error(), "ends in .jsonc") {
		t.Fatalf("toml accepted: %v", err)
	}
	if n, err := NameFromFile("/x/ci.jsonc"); n != "ci" || err != nil {
		t.Fatal(n, err)
	}
}

func TestToken(t *testing.T) {
	tok, err := NewToken("")
	if err != nil {
		t.Fatal(err)
	}
	s := tok.String()
	if len(s) != TokenLength || TokenLength != 67 || !strings.HasPrefix(s, "pbr_") {
		t.Fatalf("token %d chars", len(s))
	}
	back, err := ParseToken(" " + s + "\n")
	if err != nil || back.String() != s || string(back.Auth()) != string(tok.Auth()) {
		t.Fatalf("parse: %v", err)
	}
	if string(tok.Auth()) == string(tok.PrivateKey()) || len(tok.PublicKey()) != hybridkem.PublicKeySize || len(AuthHash(tok.Auth())) != 32 {
		t.Fatal("derived values")
	}
	var shape *ShapeError
	if _, err := ParseToken(s[:41]); !errors.As(err, &shape) || shape.Length != 41 {
		t.Fatalf("short token: %v", err)
	}
	if _, err := ParseToken(strings.ToUpper(s)); err == nil {
		t.Fatal("uppercase token accepted")
	}
}

// A services block is checked with pb service publish's rules and stored canonical, names filled in.
func TestParseServices(t *testing.T) {
	src := `{"services": [{"target": "192.168.1.10", "ports": [443, "22"]}, {"target": "10.0.0.0/24", "name": "office"},
	  {"target": "3000", "name": "app"}, {"target": "NAS.Home.Example"}], "exit_node": true}`
	r, err := Parse("lab.jsonc", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := []Service{{Target: "192.168.1.10", Name: "host-10", Ports: "22,443"}, {Target: "10.0.0.0/24", Name: "office"},
		{Target: "3000", Name: "app"}, {Target: "nas.home.example", Name: "nas"}}
	if len(r.Services) != len(want) || !r.ExitNode {
		t.Fatalf("recipe = %+v", r)
	}
	for i := range want {
		if r.Services[i] != want[i] {
			t.Errorf("service %d = %+v, want %+v", i, r.Services[i], want[i])
		}
	}
	if again, err := Parse("lab.jsonc", r.Canonical()); err != nil || string(again.Canonical()) != string(r.Canonical()) {
		t.Fatalf("canonical round trip: %v", err)
	}
	for _, c := range []struct{ src, want string }{
		{`{"services": [{"name": "x"}]}`, `a service needs "target"`},
		{`{"services": [{"target": "127.0.0.1"}]}`, `is never a LAN service`},
		{`{"services": [{"target": "169.254.169.254"}]}`, `is never a LAN service`},
		{`{"services": [{"target": "printer.local"}]}`, `is never a LAN service`},
		{`{"services": [{"target": "10.0.0.1/24"}]}`, `target is a port (3000)`},
		{`{"services": [{"target": "3000"}]}`, `a port service needs "name"`},
		{`{"services": [{"target": "3000", "name": "app", "ports": [22]}]}`, `a port service has no ports`},
		{`{"services": [{"target": "10.0.0.5", "ports": [0]}]}`, `ports is a list of ports and ranges`},
		{`{"services": [{"target": "10.0.0.5", "ports": "22,80"}]}`, `like "ports": [22, 80, "8000-8100", "53/udp"]`},
		{`{"services": [{"target": "10.0.0.5", "ports": []}]}`, `ports is a list of ports and ranges`},
		{`{"services": [{"target": "10.0.0.5", "ports": ["all"]}]}`, `there is no "all"`},
		{`{"services": [{"target": "10.0.0.5", "name": "8080"}]}`, `a service name is one lowercase DNS label`},
		{`{"services": [{"target": "10.0.0.5", "name": "a"}, {"target": "10.0.0.6", "name": "a"}]}`, `two services are named "a"`},
		{`{"services": [{"target": "10.0.0.5", "port": 22}]}`, `unknown key "port". Did you mean "ports"?`},
		{`{"exit_node": "yes"}`, `exit_node must be true or false`},
	} {
		if _, err := Parse("lab.jsonc", []byte(c.src)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.src, err, c.want)
		}
	}
}

// A tunnel's target takes what pb tunnel create takes, and nothing it would refuse on the machine later.
func TestTunnelTargets(t *testing.T) {
	for target, want := range map[string]struct {
		port   int
		origin string
	}{
		"3000": {3000, ""}, "192.168.1.10:8080": {0, "http://192.168.1.10:8080"}, "localhost:3000": {0, "http://localhost:3000"},
		"[::1]:80": {0, "http://[::1]:80"}, "nas.home.example:80": {0, "http://nas.home.example:80"},
		"https://localhost:8443": {0, "https://localhost:8443"}, "h2c://127.0.0.1:50051": {0, "h2c://127.0.0.1:50051"},
		"tcp://127.0.0.1:5432": {0, "tcp://127.0.0.1:5432"}, "udp://127.0.0.1:25565": {0, "udp://127.0.0.1:25565"}, "unix:///run/app.sock": {0, "unix:///run/app.sock"},
	} {
		r, err := Parse("ci.jsonc", []byte(`{"tunnels": [{"target": "`+target+`"}]}`))
		if err != nil {
			t.Errorf("%s: %v", target, err)
			continue
		}
		if port, origin := r.Tunnels[0].Origin(); port != want.port || origin != want.origin {
			t.Errorf("%s opens %d %q", target, port, origin)
		}
	}
	for _, target := range []string{"0", "70000", "03000", "-1", "+80", "localhost", "192.168.1.10", "10.0.0.0/24", "http://localhost", "http://localhost:80/app", "http://user:pass@localhost:80", "ftp://localhost:21", "unix://run/app.sock", "unix:///run/../app.sock", "http://:80", ":80", "a b:80"} {
		if _, err := Parse("ci.jsonc", []byte(`{"tunnels": [{"target": "`+target+`"}]}`)); err == nil || !strings.Contains(err.Error(), "target is a port (3000), a host and port") {
			t.Errorf("%s: %v", target, err)
		}
	}
	if _, err := Parse("ci.jsonc", []byte(`{"tunnels": [{"target": "80", "access": "anyone"}]}`)); err == nil || !strings.Contains(err.Error(), `access is "public" (anyone with the link), "team" or "private", not "anyone".`) {
		t.Errorf("access: %v", err)
	}
}

// testdata/token.json is a token as the console's vault module answers it (console/lib/wasm-boundary.test.ts reads the
// same file): the secret gives the same auth and public key in every build, or a recipe's machines lose their vaults.
func TestATokensKeysAreFixed(t *testing.T) {
	raw, err := os.ReadFile("testdata/token.json")
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		ID        string `json:"id"`
		Token     string `json:"token"`
		Auth      []byte `json:"auth"`
		PublicKey []byte `json:"public_key"`
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	tok, err := ParseToken(want.Token)
	if err != nil || tok.ID != want.ID || !bytes.Equal(tok.Auth(), want.Auth) {
		t.Fatalf("token = %q, %v", tok.ID, err)
	}
	if got := tok.PublicKey(); !bytes.Equal(got, want.PublicKey) {
		t.Fatalf("public key = %s", base64.StdEncoding.EncodeToString(got))
	}
}
