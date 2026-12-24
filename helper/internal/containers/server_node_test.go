package containers

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// With a node on the same machine the edge has ports 80 and 443: the proxy listens on loopback, and the node is told the
// names of the installation and where their proxy is. A node alone gets neither.
func TestAServerAndANodeShareOneMachine(t *testing.T) {
	dir := t.TempDir()
	if args, err := localServer(dir, "tunnel"); err != nil || len(args) != 0 {
		t.Fatalf("a node alone: %v %v", args, err)
	}
	c := testServerConfig()
	c.BehindEdge = true
	if err := SaveServerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	file := caddyfile(c, serverRoute{Serving: serverSlots["a"]})
	for _, want := range []string{"default_bind 127.0.0.1", "https_port 7281", "auto_https disable_redirects", "protocols h1 h2", "allow 127.0.0.1/32"} {
		if !strings.Contains(file, want) {
			t.Errorf("behind the edge the Caddyfile lacks %q:\n%s", want, file)
		}
	}
	if alone := caddyfile(testServerConfig(), serverRoute{Serving: serverSlots["a"]}); strings.Contains(alone, "7281") || strings.Contains(alone, "proxy_protocol") {
		t.Errorf("a server alone does not listen for everyone:\n%s", alone)
	}
	edge, err := localServer(dir, "tunnel")
	if err != nil || !slices.Contains(edge, "PAPERBOAT_EDGE_LOCAL_HTTPS=127.0.0.1:7281 api.pb.example.test") || !slices.Contains(edge, "api.pb.example.test:127.0.0.1") {
		t.Fatalf("the edge gets %v %v", edge, err)
	}
	relay, err := localServer(dir, "relay")
	if err != nil || !slices.Contains(relay, "api.pb.example.test:127.0.0.1") || slices.ContainsFunc(relay, func(v string) bool { return strings.HasPrefix(v, "PAPERBOAT_EDGE_LOCAL_HTTPS") }) {
		t.Fatalf("the relay gets %v %v", relay, err)
	}
	if err := os.WriteFile(dir+"/"+ServerConfigFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := localServer(dir, "tunnel"); err == nil {
		t.Fatal("an unreadable server configuration started an edge that would cut off the console")
	}
}
