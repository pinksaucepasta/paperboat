package sshnames

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestCheckerLeavesOutWebsitesAndRemembers(t *testing.T) {
	var c Checker
	var asked atomic.Int32
	answer := func(_ context.Context, host string) (bool, error) {
		asked.Add(1)
		return host != "www.home.example.org", nil
	}
	fails := func(context.Context, string) (bool, error) { asked.Add(1); return false, errors.New("no network") }
	check := func(ours func(context.Context, string) (bool, error), wantAsked int32) {
		t.Helper()
		asked.Store(0)
		got := c.Domains(t.Context(), "boats.example.test", []string{"home.example.org", "boats.example.test", "short.example"}, []string{"nas", "www"}, ours)
		if len(got) != 3 || !slices.Equal(got[0].Machines, []string{"nas"}) || got[1].Name != "boats.example.test" || got[1].Machines != nil || !slices.Equal(got[2].Machines, []string{"nas", "www"}) {
			t.Fatalf("domains %+v", got)
		}
		if asked.Load() != wantAsked {
			t.Fatalf("asked %d names, want %d", asked.Load(), wantAsked)
		}
	}
	check(answer, 4)
	check(fails, 0)
	c.names["nas.home.example.org"] = checkedName{ours: true, at: time.Now().Add(-2 * checkedOurs)}
	check(fails, 1) // without an answer the last one stands
	unsure := func(ctx context.Context, host string) (bool, error) {
		ours, _ := answer(ctx, host)
		return ours, ErrAskAgain
	}
	c.names = nil
	check(unsure, 4)
	check(unsure, 4) // it counts, and is asked for again
}
