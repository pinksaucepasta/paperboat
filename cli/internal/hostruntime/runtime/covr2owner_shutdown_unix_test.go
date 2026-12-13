//go:build darwin || linux

package runtime

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

func covR2OwnerOpenDurableStore(t *testing.T) *store.Store {
	t.Helper()
	durable, err := store.Open(context.Background(), store.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	return durable
}

// ShutdownHostd must stop the bridge (its socket stops answering) and close the
// durable store, joining both into its result.
func TestCovR2OwnerShutdownHostdStopsBridgeAndClosesStore(t *testing.T) {
	endpoint := filepath.Join(shorttemp.Dir(t), "bridge.sock")
	owner := covR2OwnerBoundOwner(endpoint)
	owner.sessionOwners = &sessionowner.Connections{}
	owner.durable = covR2OwnerOpenDurableStore(t)

	startCtx, startCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer startCancel()
	if err := owner.StartBridge(startCtx); err != nil {
		t.Fatalf("StartBridge err=%v", err)
	}
	conn, err := net.DialTimeout("unix", endpoint, time.Second)
	if err != nil {
		t.Fatalf("bridge socket not dialable before shutdown: %v", err)
	}
	_ = conn.Close()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := owner.ShutdownHostd(shutdownCtx); err != nil {
		t.Fatalf("ShutdownHostd err=%v, want nil", err)
	}
	if !owner.durable.Closed() {
		t.Fatal("durable store still open after ShutdownHostd")
	}
	conn, err = net.DialTimeout("unix", endpoint, time.Second)
	if err == nil {
		_ = conn.Close()
		t.Fatal("bridge socket still dialable after ShutdownHostd: the bridge was not stopped")
	}
}

// With no bridge ever started and an already-cancelled context, ShutdownHostd
// must still close the durable store rather than bailing on the dead context
// before cleanup.
func TestCovR2OwnerShutdownHostdWithCancelledContextStillClosesStore(t *testing.T) {
	owner := &ProcessOwner{
		sessionOwners: &sessionowner.Connections{},
		durable:       covR2OwnerOpenDurableStore(t),
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := owner.ShutdownHostd(ctx); err != nil {
		t.Fatalf("ShutdownHostd with cancelled ctx err=%v, want nil", err)
	}
	if !owner.durable.Closed() {
		t.Fatal("durable store still open after ShutdownHostd with cancelled ctx")
	}
}
