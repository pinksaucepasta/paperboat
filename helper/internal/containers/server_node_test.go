package containers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	c.OverDNS = true
	if file := caddyfile(c, serverRoute{Serving: serverSlots["a"]}); !strings.Contains(file, "auto_https disable_certs disable_redirects") || !strings.Contains(file, "api.pb.example.test {\n\t"+importCertificate+"\n") {
		t.Errorf("with certificates over DNS the proxy still asks for its own:\n%s", file)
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

// Port 443 opens only once the node runs, so a node that looked for its server there would never start.
func TestANodeAsksTheServerBesideItWithoutPort443(t *testing.T) {
	dir := t.TempDir()
	c := testServerConfig()
	c.BehindEdge = true
	if err := SaveServerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	node := filepath.Join(dir, "relay")
	if err := os.Mkdir(node, 0o700); err != nil {
		t.Fatal(err)
	}
	dialled := func(control string) string {
		args, _ := json.Marshal([]string{"-node-id", "node_1", "-control-url", control})
		for name, b := range map[string][]byte{"runtime.args": args, "runtime.credential": []byte(strings.Repeat("c", 48))} {
			if err := os.WriteFile(filepath.Join(node, name), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		client, err := newNodeClient("relay", node)
		if err != nil {
			t.Fatal(err)
		}
		defer client.http.CloseIdleConnections()
		var address string
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{ConnectStart: func(_, to string) { address = to }})
		if _, err := client.readiness(ctx); err == nil {
			t.Fatal("a server that does not run answered")
		}
		return address
	}
	if got := dialled("https://api.pb.example.test/"); got != serverSlots["a"] {
		t.Errorf("the server on this machine was asked at %q", got)
	}
	if got := dialled("https://127.0.0.1:1"); got == serverSlots["a"] {
		t.Errorf("another server was asked at this machine's: %q", got)
	}
}

// An upgrade retires the server that served once nothing is connected to it. pbh's own connection must not be what it waits
// for, and the next request goes to the server that serves now.
func TestPbhLeavesTheServerAnUpgradeRetires(t *testing.T) {
	dir := t.TempDir()
	c := testServerConfig()
	if err := SaveServerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	previous := serverSlots
	t.Cleanup(func() { serverSlots = previous })
	serverSlots = map[string]string{}
	for _, slot := range []string{"a", "b"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Slot", slot) }))
		t.Cleanup(server.Close)
		serverSlots[slot] = server.Listener.Addr().String()
	}
	client, err := serverClient(dir, "https://"+c.APIHost(), "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, slot := range []string{"a", "b"} {
		if err := WritePrivateFile(slotPath(dir), []byte(slot+"\n")); err != nil {
			t.Fatal(err)
		}
		response, err := client.Get("https://" + c.APIHost() + "/")
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if got := response.Header.Get("Slot"); got != slot {
			t.Errorf("server %s serves, and server %s was asked", slot, got)
		}
	}
}
