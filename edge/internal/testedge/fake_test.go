package testedge

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/usage"
)

func TestFakeUsageReconcilesMaximumByEpochAndRevision(t *testing.T) {
	fake := New()
	key := usage.Key{Node: "n", Epoch: "e", Environment: "env", Route: "r", Revision: 4, Direction: "egress"}
	ctx := context.Background()
	first := control.UsageReport{OperationID: "op_1", Key: key, Bytes: 1024, Interval: [2]time.Time{time.Unix(1, 0), time.Unix(2, 0)}}
	result, err := fake.ReportUsage(ctx, first)
	if err != nil || result.Delta != 1024 {
		t.Fatalf("first = %+v, %v", result, err)
	}
	duplicate, err := fake.ReportUsage(ctx, first)
	if err != nil || duplicate.Delta != 1024 {
		t.Fatalf("duplicate = %+v, %v", duplicate, err)
	}
	lower := first
	lower.OperationID, lower.Bytes = "op_2", 512
	result, err = fake.ReportUsage(ctx, lower)
	if err != nil || result.Delta != 0 {
		t.Fatalf("lower = %+v, %v", result, err)
	}
	higher := first
	higher.OperationID, higher.Bytes = "op_3", 2048
	result, err = fake.ReportUsage(ctx, higher)
	if err != nil || result.Delta != 1024 {
		t.Fatalf("higher = %+v, %v", result, err)
	}
	newEpoch := higher
	newEpoch.OperationID, newEpoch.Key.Epoch, newEpoch.Bytes = "op_4", "e2", 100
	result, err = fake.ReportUsage(ctx, newEpoch)
	if err != nil || result.Delta != 100 {
		t.Fatalf("new epoch = %+v, %v", result, err)
	}
	newRevision := higher
	newRevision.OperationID, newRevision.Key.Revision, newRevision.Bytes = "op_5", 5, 1
	result, err = fake.ReportUsage(ctx, newRevision)
	if err != nil || result.Delta != 1 {
		t.Fatalf("new revision = %+v, %v", result, err)
	}
}

func TestFakeNodeLifecycle(t *testing.T) {
	fake := New()
	trust, trustErr := newTestProcessCarrierServerTrust("n", "p", "edge.example.test", time.Now().UTC(), time.Hour)
	if trustErr != nil {
		t.Fatal(trustErr)
	}
	if err := fake.RegisterNode(context.Background(), control.NodeRegistration{NodeID: "n", ProcessEpoch: "p", CarrierEndpoint: control.ConnectorEndpoint{Host: "edge.example.test", TCPPort: 7272, QUICPort: 7273}, CarrierServerSPKISHA256: trust.SPKISHA256, CarrierServerCertificateChainPEM: trust.CertificateChainPEM}); err != nil {
		t.Fatal(err)
	}
	if _, err := fake.Heartbeat(context.Background(), control.NodeObservation{NodeID: "n", ProcessEpoch: "p", Ready: true, At: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
	if node, ok := fake.Node("n"); !ok || !node.Ready {
		t.Fatalf("node = %+v, %v", node, ok)
	}
	if registration, ok := fake.Registration("n"); !ok || registration.NodeID != "n" {
		t.Fatalf("registration = %+v, %v", registration, ok)
	}
	route := control.RouteAssignment{RouteID: "r", Revision: 2, Environment: "env", Generation: 3, NodeID: "n"}
	if err := fake.SetRoute(route); err != nil {
		t.Fatal(err)
	}
	route.Revision = 1
	if err := fake.SetRoute(route); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("stale route = %v", err)
	}
}
