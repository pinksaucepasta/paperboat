package daemoncmd

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// An update hands the daemon over by stopping it before the machine guard restarts. A reconcile failure once the
// stop has begun (the guard connection breaking: broken_pipe) is the stop itself and is not reported (canaries
// 2026-12-07 logged "could not reconcile local machine access ... (broken_pipe)").
func TestStoppingCoordinatorReportsNoReconcileFailure(t *testing.T) {
	reports := 0
	c := &Coordinator{cfg: CoordinatorConfig{ReportReconcileError: func(error) { reports++ }}}
	c.stopping.Store(true)
	c.reportReconcileFailure(t.Context(), "reconciliation", errors.New("write: broken pipe"))
	if reports != 0 {
		t.Fatalf("a reconcile failure during the stop was reported %d times", reports)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	c.stopping.Store(false)
	c.reportReconcileFailure(canceled, "reconciliation", errors.New("write: broken pipe"))
	if reports != 0 {
		t.Fatal("a reconcile failure of a canceled lifecycle was reported")
	}
	c.reportReconcileFailure(t.Context(), "reconciliation", errors.New("write: broken pipe"))
	if reports != 1 {
		t.Fatalf("a running coordinator's reconcile failure was reported %d times, want 1", reports)
	}
}

// A planned stop lets an open local forward finish (bounded) instead of cutting it, and stops accepting new ones.
func TestStopDrainsOpenForwardsBounded(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	route := &guardedRoute{listener: listener, cancel: func() {}}
	route.wg.Add(1)
	route.active = 1
	c := &Coordinator{routes: map[string]*guardedRoute{"m": route}}
	time.AfterFunc(200*time.Millisecond, route.finishForward)
	started := time.Now()
	c.drainForwards(5 * time.Second)
	if took := time.Since(started); took < 150*time.Millisecond || took > 3*time.Second {
		t.Fatalf("drain took %v, want it to wait for the forward (~200 ms)", took)
	}
	if !route.isDraining() {
		t.Fatal("the route still accepts new forwards")
	}
	if _, err := net.DialTimeout("tcp", listener.Addr().String(), 200*time.Millisecond); err == nil {
		t.Fatal("the route's listener still accepts")
	}

	stuck := &guardedRoute{listener: &net.TCPListener{}, cancel: func() {}}
	stuck.wg.Add(1)
	stuck.active = 1
	c = &Coordinator{routes: map[string]*guardedRoute{"m": stuck}}
	started = time.Now()
	c.drainForwards(300 * time.Millisecond)
	if took := time.Since(started); took < 250*time.Millisecond || took > 2*time.Second {
		t.Fatalf("a forward that never ends held the drain %v, want the 300 ms bound", took)
	}
	c.drainForwards(0) // zero: no wait
}
