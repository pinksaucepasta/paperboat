package edgehttp

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
)

// A machine keeps a primary and a standby carrier of one identity on each edge (cloudflared's HA
// connections). The standby must not evict the primary; when one dies its open streams end, the
// other's streams survive, and a new request is served by the survivor at once (no re-attach hold).
func TestDurableStandbyCarrierServesAtOnceWhenSiblingDies(t *testing.T) {
	registry, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	rule := replicaRule()
	identity := replicaIdentity(rule.HostID, rule.ConnectorID, rule.ConnectorSessionID, rule.ConfigGeneration)
	primary, primaryClient := testEdgePreviewCarrierPair(t, identity)
	standby, standbyClient := testEdgePreviewCarrierPair(t, identity)
	state := replicaState(rule, rule.ConfigGeneration, rule.AssignmentID, "zone_a", time.Millisecond, 8)
	if err := registry.AttachReplica(primary, "key", "thumb", state); err != nil {
		t.Fatal(err)
	}
	if err := registry.AttachReplica(standby, "key", "thumb", state); err != nil {
		t.Fatal(err)
	}
	if registry.Len() != 2 {
		t.Fatalf("registry holds %d carriers, want primary and standby", registry.Len())
	}
	type accepted struct {
		client *datacarrier.Client
		stream *datacarrier.Stream
	}
	streams := make(chan accepted, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, client := range []*datacarrier.Client{primaryClient, standbyClient} {
		go func() {
			for {
				stream, _, err := client.AcceptStream(ctx)
				if err != nil {
					return
				}
				streams <- accepted{client, stream}
			}
		}()
	}
	open := func(requestID string) (io.ReadWriteCloser, accepted) {
		t.Helper()
		stream, err := registry.OpenRouteStream(context.Background(), rule, requestID)
		if err != nil {
			t.Fatalf("open %s: %v", requestID, err)
		}
		t.Cleanup(func() { _ = stream.Close() })
		select {
		case got := <-streams:
			return stream, got
		case <-time.After(5 * time.Second):
			t.Fatalf("no carrier accepted %s", requestID)
		}
		return nil, accepted{}
	}
	first, firstSide := open("request_first")
	second, secondSide := open("request_second")
	if firstSide.client == secondSide.client {
		t.Fatal("both streams went to one carrier; want them spread over primary and standby")
	}
	dying := primary
	if firstSide.client == standbyClient {
		dying = standby
	}
	if err := dying.Close(); err != nil {
		t.Fatal(err)
	}
	// The stream on the dead carrier ends.
	_ = first
	readDone := make(chan error, 1)
	go func() { _, err := firstSide.stream.Read(make([]byte, 1)); readDone <- err }()
	select {
	case err := <-readDone:
		if err == nil {
			t.Fatal("stream on the dead carrier read data, want end")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream on the dead carrier did not end")
	}
	// A new request is served by the survivor without waiting for a re-attach.
	started := time.Now()
	_, thirdSide := open("request_third")
	if elapsed := time.Since(started); elapsed > 100*time.Millisecond {
		t.Fatalf("new request waited %v for a carrier, want the standby at once", elapsed)
	}
	if thirdSide.client != secondSide.client {
		t.Fatal("new request did not go to the surviving carrier")
	}
	// The survivor's open stream still carries data.
	if _, err := second.Write([]byte("x")); err != nil {
		t.Fatalf("surviving stream write: %v", err)
	}
	buffer := make([]byte, 1)
	if _, err := io.ReadFull(secondSide.stream, buffer); err != nil || buffer[0] != 'x' {
		t.Fatalf("surviving stream read %q err=%v", buffer, err)
	}
}
