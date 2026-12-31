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
		}, changed)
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
		for range 30 { // a busy minute: one run at its start, and one after the gap for what came meanwhile
			select {
			case changed <- struct{}{}:
			default:
			}
			time.Sleep(2 * time.Second)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if runs != 3 {
			t.Fatalf("ran %d times in all, want 3", runs)
		}
	})
}
