package derpquic

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"tailscale.com/types/key"
)

// A relay process shutdown (pbh swapping the relay image) announces the drain to the control plane while its
// carriers are still up, then ends them with ErrDraining at once and refuses the redial, as an operator drain
// does at its deadline: the client moves to its backup relay within a second instead of waiting for a restart.
func TestDrainAnnouncedEndsCarriersAtOnceAfterTheAnnouncement(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	cert := certificate(t)
	c := f.client(address, cert, f.grant(key.NewNode().Public(), cert, "a"))
	connect(t, c)
	var announcedWith int
	start := time.Now()
	s.DrainAnnounced(t.Context(), func(context.Context) error {
		st := s.Snapshot()
		if !st.Draining {
			t.Error("announced before draining")
		}
		announcedWith = st.Connections
		return errors.New("control plane unreachable") // a failed announcement must not hold the carriers
	})
	if announcedWith != 1 {
		t.Fatalf("connections at the announcement = %d, want 1 (announce before ending carriers)", announcedWith)
	}
	if _, _, err := c.RecvDetail(); !errors.Is(err, ErrDraining) {
		t.Fatalf("carrier ended with %v, want ErrDraining", err)
	}
	if pause := time.Since(start); pause > time.Second {
		t.Fatalf("carrier ended %v after shutdown began, want at most 1s", pause)
	}
	ctx, cancel := context.WithTimeout(t.Context(), waitBound)
	defer cancel()
	if err := c.Connect(ctx); !errors.Is(err, ErrDraining) {
		t.Fatalf("redial = %v, want ErrDraining", err)
	}
}

// An announcement stuck behind a slow control plane does not hold the carriers past its one-second bound.
func TestDrainAnnouncedBoundsAStuckAnnouncement(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	cert := certificate(t)
	c := f.client(address, cert, f.grant(key.NewNode().Public(), cert, "a"))
	connect(t, c)
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	s.DrainAnnounced(t.Context(), func(context.Context) error { <-release; return nil })
	if _, _, err := c.RecvDetail(); !errors.Is(err, ErrDraining) {
		t.Fatalf("carrier ended with %v, want ErrDraining", err)
	}
	// One second of bound, well under the 5 s drain deadline that would end the carriers anyway.
	if pause := time.Since(start); pause > 3*time.Second {
		t.Fatalf("carrier ended %v after shutdown began, want about 1s", pause)
	}
}

// A capacity refusal stays ErrOverload, so clients do not read a full relay as one leaving service.
func TestDrainingAndCapacityRefusalsAreDistinct(t *testing.T) {
	if !errors.Is(classify(&quic.ApplicationError{ErrorCode: quic.ApplicationErrorCode(ErrDraining.Code)}), ErrDraining) {
		t.Fatal("draining close code not classified as ErrDraining")
	}
	if errors.Is(classify(&quic.ApplicationError{ErrorCode: 3}), ErrDraining) || ErrDraining.Fatal() {
		t.Fatal("capacity refusal read as draining, or draining fatal")
	}
}
