//go:build linux || darwin

package machineguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The guard answers on its socket before its CA and trust step finishes (key generation, update-ca-certificates,
// a keychain prompt: up to guardTrustTimeout), so a daemon started with it connects at once (E2E G-52).
func TestGuardSocketAnswersBeforeTheCAIsReady(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("Serve needs root-owned state directories")
	}
	stubApplyPolicy(t, nil)
	release := make(chan struct{})
	previous := prepareGuardCA
	prepareGuardCA = func(_ *guardServer, ctx context.Context) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}
	t.Cleanup(func() { prepareGuardCA = previous })
	root, err := os.MkdirTemp("/tmp", "pbca")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	cfg := Config{StateDir: filepath.Join(root, "state"), Socket: filepath.Join(root, "run", "control.sock")}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, cfg) }()
	defer func() { cancel(); close(release); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		client, err := Connect(context.Background(), cfg.Socket)
		if err == nil {
			status, err := client.Status(context.Background())
			client.Close()
			if err != nil || status.TrustReady {
				t.Fatalf("status=%+v err=%v; want an answer with trust not ready", status, err)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the guard did not answer while its CA was being prepared: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
