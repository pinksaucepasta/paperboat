package edgehttp

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"testing"
	"time"
)

func TestDurableProbeRefusalClosesItsStreamAndRecovers(t *testing.T) {
	identity := replicaIdentity("host_pinned", "connector_pinned", "session_pinned", 3)
	carrier, connector := testEdgeLeaseCarrierPair(t, identity)
	rule := replicaRule()
	rule.Protocol = "http"
	registry, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	if err := registry.AttachReplica(carrier, "key", "thumb", replicaState(rule, 3, rule.AssignmentID, "region_01", time.Millisecond, 2)); err != nil {
		t.Fatal(err)
	}
	worker := make(chan error, 1)
	go func() {
		for _, ack := range []byte{0, 1} {
			stream, open, err := connector.AcceptStream(t.Context())
			if err != nil {
				worker <- err
				return
			}
			if open.Kind != "connector_ready" {
				err = errors.New("probe opened " + open.Kind)
			} else {
				_, err = stream.Write([]byte{ack})
			}
			if err != nil {
				_ = stream.Close()
				worker <- err
				return
			}
			var b [1]byte
			_, err = stream.Read(b[:])
			_ = stream.Close()
			if err == nil {
				worker <- errors.New("probe did not close stream")
				return
			}
		}
		worker <- nil
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err = registry.ProbeRoutes(ctx, []route.RouteRule{rule})
	if !errors.Is(err, ErrDataCarrierRouteUnavailable) {
		t.Fatalf("refused probe = %v", err)
	}
	if err := registry.ProbeRoutes(ctx, []route.RouteRule{rule}); err != nil {
		t.Fatalf("healthy retry = %v", err)
	}
	select {
	case err := <-worker:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("probe workers did not stop")
	}
}
