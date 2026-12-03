package derpquic

import (
	"context"
	"errors"
	"testing"
	"time"

	"tailscale.com/types/key"
)

// A relay process shutdown (pbh swapping the relay image) announces the drain to the control plane while its
// carriers are still up, then ends them with ErrOverload at once and refuses the redial, as an operator drain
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
	if _, _, err := c.RecvDetail(); !errors.Is(err, ErrOverload) {
		t.Fatalf("carrier ended with %v, want ErrOverload", err)
	}
	if pause := time.Since(start); pause > time.Second {
		t.Fatalf("carrier ended %v after shutdown began, want at most 1s", pause)
	}
	ctx, cancel := context.WithTimeout(t.Context(), waitBound)
	defer cancel()
	if err := c.Connect(ctx); !errors.Is(err, ErrOverload) {
		t.Fatalf("redial = %v, want ErrOverload", err)
	}
}
