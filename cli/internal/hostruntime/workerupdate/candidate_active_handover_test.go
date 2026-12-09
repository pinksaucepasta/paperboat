//go:build darwin || linux

package workerupdate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// handoverHostd answers with the previous generation's worker (or a refused socket) for its first reads, as the old
// hostd does while it still holds the hostd socket during the listener handover.
type handoverHostd struct {
	*fakeHostd
	previous hostdproto.Status
	oldReads int
	refused  int
	reads    int
}

func (h *handoverHostd) Active(ctx context.Context) (hostdproto.Status, error) {
	h.reads++
	if h.refused > 0 {
		h.refused--
		return hostdproto.Status{}, errors.New("connect: connection refused")
	}
	if h.oldReads > 0 {
		h.oldReads--
		return h.previous, nil
	}
	return h.fakeHostd.Active(ctx)
}

// G-25 macOS full2 #2: validation read the worker status once, 1 s after the network moved, while the previous
// generation still answered on the hostd socket, and rolled a healthy candidate back as health_failed. It now waits
// for the candidate's generation within a bound.
func TestAwaitCandidateActiveWaitsOutTheListenerHandover(t *testing.T) {
	release := Release{Version: "2026.12.08.3", HostdAPIMin: 1, HostdAPIMax: 1}
	candidate := hostdproto.Status{State: hostdproto.StateActive, WorkerID: workerID(release.Version), APIVersion: 1, Epoch: 7}
	previous := hostdproto.Status{State: hostdproto.StateActive, WorkerID: workerID("2026.12.08.1"), APIVersion: 1, Epoch: 6}
	hostd := &handoverHostd{fakeHostd: &fakeHostd{active: candidate}, previous: previous, oldReads: 3, refused: 1}
	manager := &Manager{config: Config{Hostd: hostd}}
	status, err := manager.awaitCandidateActive(context.Background(), release)
	if err != nil || status.WorkerID != candidate.WorkerID || hostd.reads != 5 {
		t.Fatalf("status=%+v err=%v reads=%d", status, err, hostd.reads)
	}
	// A candidate whose generation never answers still fails, after the bound.
	hostd = &handoverHostd{fakeHostd: &fakeHostd{active: previous}, previous: previous}
	manager = &Manager{config: Config{Hostd: hostd}}
	started := time.Now()
	if _, err := manager.awaitCandidateActive(context.Background(), release); !errors.Is(err, ErrInvalidRelease) || time.Since(started) < candidateActiveWait {
		t.Fatalf("a candidate that never answers: err=%v after %s", err, time.Since(started))
	}
	// A refused socket that never recovers fails with that error, and a cancelled validation stops at once.
	refused := &fakeHostd{activeErr: errors.New("connect: connection refused")}
	manager = &Manager{config: Config{Hostd: refused}}
	if _, err := manager.awaitCandidateActive(context.Background(), release); err == nil || errors.Is(err, ErrInvalidRelease) {
		t.Fatalf("a socket that never answers: err=%v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := manager.awaitCandidateActive(ctx, release); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: err=%v", err)
	}
}
