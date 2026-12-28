package runtime

import (
	"context"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
)

// A redial gives one machine two carriers with the same admission. The end of either one closed the machine's browser
// terminals on the other too, and every later one was refused as stale until the machine connected anew
// (hp, 2026-12-27: six hours).
func TestBrowserTerminalsOutliveOneOfTwoCarriersOfTheSameAdmission(t *testing.T) {
	admission := runtimeAdmission(t)
	node, epoch := admission.Binding.EdgeNodeID, admission.Binding.EdgeProcessEpoch
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: node, ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := edgehttp.NewRuntimeRouteRegistry(edgehttp.RuntimeRouteRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	hub := edgehttp.NewBrowserTerminalHub()
	w := &RuntimeCarrierWorker{Source: &runtimeSourceFake{admissions: []runtimewire.Admission{admission}}, Expected: expected, Routes: routes, BrowserTerminalHub: hub, Interval: 20 * time.Millisecond, Timeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Shutdown(context.Background()) }()
	waitRuntime(t, func() bool { return len(expected.Snapshot()) == 1 })
	held, err := control.ExpectedRuntimeAdmissionOnNode(admission, node, epoch, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	connect := func(name string) (end func()) {
		server, _ := streamingCarrier(t, held.Identity, expected, name)
		handler, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); _ = w.Handle(handler, server) }()
		waitRuntime(t, func() bool { r, ok := routes.Lookup(admission.Hostname); return ok && r.Server == server })
		return func() { stop(); <-done; _ = server.Close() }
	}
	key := edgehttp.BrowserTerminalSessionKey{RouteID: held.RouteID, TerminalSessionID: "terminal_1", ProcessGeneration: held.Identity.ProcessGeneration}
	opens := func(attachment string) bool {
		_, err := hub.Subscribe(key, browserTerminalFence(held), attachment)
		return err == nil
	}
	endFirst := connect("first")
	endSecond := connect("second")
	waitRuntime(t, func() bool { return opens("before") })
	endSecond()
	if !opens("after") {
		t.Fatal("the end of one carrier closed the terminals of the machine's other carrier")
	}
	if _, ok := routes.Lookup(admission.Hostname); !ok {
		t.Fatal("the machine's other carrier does not serve on at once")
	}
	endFirst()
	if opens("none") {
		t.Fatal("a terminal opened with no carrier left")
	}
}
