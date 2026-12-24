//go:build darwin || linux || windows

package runtime

import (
	"net/http"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
)

// Request capture the owner switched on for a tunnel is still on after the daemon restarts: its route comes back from
// the server.
func TestTunnelRequestCaptureSurvivesADaemonRestart(t *testing.T) {
	root := t.TempDir()
	start := func() *inspector.Store {
		t.Helper()
		_, store, _, err := newInspectorService("https://api.example.test", root, http.DefaultTransport)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	store := start()
	if err := store.SetPolicy("rte_tunnel_a_default", inspector.ResourcePolicy{Enabled: true, CaptureRequestBody: true}); err != nil {
		t.Fatal(err)
	}
	for restart := 1; restart <= 2; restart++ { // the second start reads the file the first one wrote back
		store = start()
		if !store.Enabled("rte_tunnel_a_default") {
			t.Fatalf("restart %d switched the tunnel's request capture off", restart)
		}
	}
}
