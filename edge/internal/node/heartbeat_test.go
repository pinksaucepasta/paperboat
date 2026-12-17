package node

import (
	"context"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/testedge"
)

func readyManager(t *testing.T) *Manager {
	t.Helper()
	state := New("edge_test_01")
	if !state.MarkReady() {
		t.Fatal("ready transition failed")
	}
	manager, err := NewManager(state)
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func TestRegisterAndHeartbeatReportsDrainObservation(t *testing.T) {
	manager := readyManager(t)
	fake := testedge.New()
	at := time.Unix(100, 0).UTC()
	trust, err := newTestProcessCarrierServerTrust("edge_test_01", "epoch", "edge.example.test", time.Now().UTC(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	registration := control.NodeRegistration{NodeID: "edge_test_01", EdgePool: "default", Artifact: "artifact", Protocol: "1.0", ProcessEpoch: "epoch", CarrierEndpoint: control.ConnectorEndpoint{Host: "edge.example.test", TCPPort: 7272, QUICPort: 7273}, CarrierServerSPKISHA256: trust.SPKISHA256, CarrierServerCertificateChainPEM: trust.CertificateChainPEM}
	if _, err := manager.RegisterAndHeartbeat(context.Background(), fake, registration, at); err != nil {
		t.Fatal(err)
	}
	observation, ok := fake.Node(registration.NodeID)
	if !ok || !observation.Ready || observation.Draining || !observation.At.Equal(at) {
		t.Fatalf("observation = %+v, %v", observation, ok)
	}
	if !manager.state.BeginDrain(at.Add(time.Minute)) {
		t.Fatal("drain transition failed")
	}
	if _, err := manager.RegisterAndHeartbeat(context.Background(), fake, registration, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	observation, _ = fake.Node(registration.NodeID)
	if observation.Ready || !observation.Draining {
		t.Fatalf("drain observation = %+v", observation)
	}
}
