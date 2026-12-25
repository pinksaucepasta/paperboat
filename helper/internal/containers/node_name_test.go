package containers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// pbh names its node for every component's events: a global node by its server name's label, a server installation
// by its host, a self-hosted relay or edge not at all.
func TestNodeNameForEveryInstallation(t *testing.T) {
	saved := hostname
	hostname = func() (string, error) { return "Paperboat-Server-1.example.test", nil }
	defer func() { hostname = saved }()

	selfHosted := t.TempDir()
	state := `{"version":1,"config":{"name":"My Relay","endpoint_host":"relay.example.test"},"claim":{"scope_type":"customer"}}`
	if err := os.WriteFile(filepath.Join(selfHosted, "selfhost.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := NodeName(selfHosted); got != "" {
		t.Fatalf("self-hosted node named %q", got)
	}
	global := t.TempDir()
	state = `{"version":1,"config":{"endpoint_host":"europe-helsinki-1.example.test"},"claim":{"scope_type":"global"}}`
	if err := os.WriteFile(filepath.Join(global, "selfhost.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := NodeName(global); got != "europe-helsinki-1" {
		t.Fatalf("global node named %q", got)
	}

	server := t.TempDir()
	if err := os.WriteFile(filepath.Join(server, ServerConfigFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := NodeName(server); got != "paperboat-server-1" {
		t.Fatalf("server installation named %q", got)
	}
	args := strings.Join(serverArgs(server, testServerConfig(), "x", false, serverRun{slot: "a"}), " ")
	if !strings.Contains(args, "--env "+reporting.NodeNameEnv+"=paperboat-server-1") {
		t.Fatalf("the server container is not given its node name: %s", args)
	}
	// A node joins on the same machine: the next pbh apply must not see another server.
	if err := os.WriteFile(filepath.Join(server, "selfhost.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	if after := strings.Join(serverArgs(server, testServerConfig(), "x", false, serverRun{slot: "a"}), " "); after != args {
		t.Fatalf("the server changed with the node: %s, before %s", after, args)
	}
}
