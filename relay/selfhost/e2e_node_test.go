package selfhost

import (
	"context"
	"encoding/json"
	"os"
	"os/signal"
	"syscall"
	"testing"
)

// TestE2ESelfhostNode is the edge-and-relay node of server/ee/e2e TestE2ECore: RunBinaries on the installation settings in
// PAPERBOAT_E2E_SELFHOST_CONFIG until SIGTERM, so the real paperboat-edge and paperboat-relay built from the tree run as its
// children. TestE2ECore starts it again on the claimed installation like a deploy.
func TestE2ESelfhostNode(t *testing.T) {
	dir, binaries := os.Getenv("PAPERBOAT_E2E_SELFHOST_DIR"), os.Getenv("PAPERBOAT_E2E_SELFHOST_BINARIES")
	if dir == "" {
		t.Skip("child process of server/ee/e2e TestE2ECore")
	}
	var config Config
	if err := json.Unmarshal([]byte(os.Getenv("PAPERBOAT_E2E_SELFHOST_CONFIG")), &config); err != nil {
		t.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	if err := RunBinaries(ctx, dir, binaries, config, os.Stderr); err != nil {
		t.Fatal(err)
	}
}
