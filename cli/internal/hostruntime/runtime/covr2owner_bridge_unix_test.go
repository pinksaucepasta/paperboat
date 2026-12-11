//go:build darwin || linux

package runtime

import (
	"bytes"
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// covR2OwnerSessions satisfies bridge.Run's non-nil Sessions check; no test here
// sends the bridge a terminal request, so the embedded nil service is never called.
type covR2OwnerSessions struct{ session.Service }

func covR2OwnerBoundOwner(endpoint string) *ProcessOwner {
	owner := &ProcessOwner{sessions: covR2OwnerSessions{}}
	owner.BindLifecycle(endpoint, bytes.Repeat([]byte{0x2a}, 32),
		func() hostdproto.Status {
			return hostdproto.Status{State: hostdproto.StateActive, WorkerID: "covR2OwnerWorker", Epoch: 1}
		},
		func(string, uint64) (func(), error) { return func() {}, nil },
	)
	return owner
}

// StartBridge must refuse an owner whose lifecycle was never bound, and must
// surface a bridge listen failure promptly through Ready instead of hanging
// hostd startup. (A missing socket directory is not a listen failure — the
// socket layer creates it — so the listen-error case uses a relative endpoint,
// which ListenWorkloads refuses outright.)
func TestCovR2OwnerStartBridgeRefusesUnboundAndPropagatesListenError(t *testing.T) {
	if err := (&ProcessOwner{}).StartBridge(context.Background()); !errors.Is(err, ErrHostInvalid) {
		t.Fatalf("unbound StartBridge err=%v, want ErrHostInvalid", err)
	}

	owner := covR2OwnerBoundOwner("relative-bridge.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := owner.StartBridge(ctx)
	if !errors.Is(err, session.ErrOwnerUnavailable) || !errors.Is(err, hostdproto.ErrSocketConfig) {
		t.Fatalf("StartBridge with unlistenably configured bridge err=%v, want the listen failure via Ready (ErrOwnerUnavailable + ErrSocketConfig), not a hang or ctx error", err)
	}
}

func TestCovR2OwnerStartBridgeServesDialableSocket(t *testing.T) {
	endpoint := filepath.Join(shorttemp.Dir(t), "bridge.sock")
	owner := covR2OwnerBoundOwner(endpoint)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := owner.StartBridge(ctx); err != nil {
		t.Fatalf("StartBridge on a valid socket err=%v, want nil", err)
	}
	defer func() {
		owner.stop()
		<-owner.done
	}()
	conn, err := net.DialTimeout("unix", endpoint, time.Second)
	if err != nil {
		t.Fatalf("bridge socket %q not dialable after successful StartBridge: %v", endpoint, err)
	}
	_ = conn.Close()
}
