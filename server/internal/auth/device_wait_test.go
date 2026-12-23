package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestHeldPollWaitEndsPendingUnlessTheRequestEnds(t *testing.T) {
	pending := func(context.Context) (bool, error) { return true, nil }
	drained := make(chan struct{})
	close(drained)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, tc := range map[string]struct {
		ctx       context.Context
		draining  <-chan struct{}
		wait      time.Duration
		isPending func(context.Context) (bool, error)
		decided   bool
		err       error
	}{
		"decided":          {t.Context(), nil, time.Minute, func(context.Context) (bool, error) { return false, nil }, true, nil},
		"failed read":      {t.Context(), nil, time.Minute, func(context.Context) (bool, error) { return false, errors.New("connection reset") }, false, nil},
		"server draining":  {t.Context(), drained, time.Minute, pending, false, nil},
		"undecided":        {t.Context(), nil, time.Second, pending, false, nil},
		"request canceled": {cancelled, nil, time.Minute, pending, false, context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			decided, err := waitDecision(tc.ctx, tc.draining, tc.wait, tc.isPending)
			if decided != tc.decided || !errors.Is(err, tc.err) {
				t.Fatalf("decided=%t err=%v, want %t %v", decided, err, tc.decided, tc.err)
			}
			if took := time.Since(started); took > 10*time.Second {
				t.Fatalf("took %s", took)
			}
		})
	}
}
