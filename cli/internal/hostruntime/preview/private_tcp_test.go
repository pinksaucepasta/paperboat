package preview

import (
	"context"
	"errors"
	"testing"
)

// Ported from the deleted TestStartPrivateTCPProxyBoundsLifecycleAndRejectsInvalidTarget
// (private_tcp_test.go at 6a15de71): StartPrivateTCPProxy is gone; its successor is
// StartPrivateTCPAccess. An empty RouteID is the invalid request, and a source that
// cannot open a stream is the unavailable carrier (the deleted preflight stream-close
// assertion has no live analogue: no stream exists when OpenPrivateTCP fails).
func TestStartPrivateTCPProxyBoundsLifecycleAndRejectsInvalidTarget(t *testing.T) {
	if _, err := (&MachinePreviewRuntime{}).StartPrivateTCPAccess(context.Background(), PrivateTCPAccessRequest{}); !errors.Is(err, ErrPrivateTCPClientInvalid) {
		t.Fatalf("invalid target error=%v, want %v", err, ErrPrivateTCPClientInvalid)
	}

	machine := &MachinePreviewRuntime{private: &PrivateAccessSource{}}
	proxy, err := machine.StartPrivateTCPAccess(context.Background(), PrivateTCPAccessRequest{RouteID: "route_1", MaximumConnections: 1})
	if err == nil {
		_ = proxy.Close()
		t.Fatal("unavailable target unexpectedly started")
	}
	if !errors.Is(err, ErrPrivateTCPClientUnavailable) {
		t.Fatalf("unavailable target error=%v", err)
	}
}

// Ported from the deleted TestStartPrivateTCPProxyRejectsNilContext: the successor
// StartPrivateTCPAccess rejects a nil context (and a nil runtime) as invalid.
func TestStartPrivateTCPProxyRejectsNilContext(t *testing.T) {
	var nilContext context.Context
	if _, err := (&MachinePreviewRuntime{}).StartPrivateTCPAccess(nilContext, PrivateTCPAccessRequest{RouteID: "route_1"}); !errors.Is(err, ErrPrivateTCPClientInvalid) {
		t.Fatalf("nil context error=%v", err)
	}
	var nilRuntime *MachinePreviewRuntime
	if _, err := nilRuntime.StartPrivateTCPAccess(context.Background(), PrivateTCPAccessRequest{RouteID: "route_1"}); !errors.Is(err, ErrPrivateTCPClientInvalid) {
		t.Fatalf("nil runtime error=%v", err)
	}
}
