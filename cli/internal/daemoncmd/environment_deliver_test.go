package daemoncmd

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestNewMachinesAreGivenENVOncePerChangeAndAFailureIsNotRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		runs := 0
		changed := make(chan struct{}, 1)
		go deliverEnvironment(ctx, func(context.Context, ...string) ([]byte, error) {
			runs++
			return nil, errors.New("no network")
		}, changed, environmentDeliverGap)
		time.Sleep(time.Hour)
		synctest.Wait()
		if runs != 0 {
			t.Fatalf("ran %d times without a change", runs)
		}
		changed <- struct{}{}
		time.Sleep(time.Hour)
		synctest.Wait()
		if runs != 1 {
			t.Fatalf("ran %d times for one change", runs)
		}
	})
}
