//go:build darwin || linux || windows

package hostruntimecmd

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// covR2SessChildHandoverWorker is a registryWorker that also implements
// listenerHandover, like a Windows worker can.
type covR2SessChildHandoverWorker struct {
	registryWorker
	bindCalls int
}

func (w *covR2SessChildHandoverWorker) StopAccepting(context.Context) error   { return nil }
func (w *covR2SessChildHandoverWorker) ResumeAccepting(context.Context) error { return nil }
func (w *covR2SessChildHandoverWorker) BindControlPlane(context.Context) error {
	w.bindCalls++
	return nil
}

func TestCovR2SessChildWithActiveListenerRefusesWithoutAHandoverWorker(t *testing.T) {
	sentinel := errors.New("covR2SessChild sentinel step failure")
	ownedWith := func(process workerProcess) *ownedWorkers {
		return &ownedWorkers{active: "w", workers: map[string]*ownedWorker{"w": {process: process}}}
	}

	t.Run("no active worker", func(t *testing.T) {
		owned := &ownedWorkers{workers: map[string]*ownedWorker{}}
		calls := 0
		err := owned.withActiveListener(func(listenerHandover) error { calls++; return nil })
		if err == nil || !strings.Contains(err.Error(), "no active runtime worker") {
			t.Fatalf("err = %v, want a no-active-worker refusal", err)
		}
		if calls != 0 {
			t.Fatalf("step ran %d times without an active worker, want 0", calls)
		}
	})

	t.Run("active worker cannot hand over", func(t *testing.T) {
		owned := ownedWith(&registryWorker{})
		calls := 0
		err := owned.withActiveListener(func(listenerHandover) error { calls++; return nil })
		if err == nil || !strings.Contains(err.Error(), "cannot hand its listener over") {
			t.Fatalf("err = %v, want a cannot-hand-over refusal", err)
		}
		if calls != 0 {
			t.Fatalf("step ran %d times for a non-handover worker, want 0", calls)
		}
	})

	t.Run("handover worker runs the step and its error propagates", func(t *testing.T) {
		worker := &covR2SessChildHandoverWorker{}
		owned := ownedWith(worker)
		calls := 0
		var got listenerHandover
		err := owned.withActiveListener(func(w listenerHandover) error {
			calls++
			got = w
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want the step's sentinel error", err)
		}
		if calls != 1 {
			t.Fatalf("step ran %d times, want 1", calls)
		}
		if got != listenerHandover(worker) {
			t.Fatalf("step received %T, want the active handover worker", got)
		}

		err = owned.withActiveListener(func(w listenerHandover) error {
			return w.BindControlPlane(context.Background())
		})
		if err != nil {
			t.Fatalf("bind step: %v, want nil", err)
		}
		if worker.bindCalls != 1 {
			t.Fatalf("BindControlPlane ran %d times, want 1", worker.bindCalls)
		}
	})
}
