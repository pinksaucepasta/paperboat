package server

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	"github.com/pinksaucepasta/paperboat/shared/nativeflow"
)

// flowTestSink refuses every upload, so the flow log stays in its file.
type flowTestSink struct{}

func (flowTestSink) ReportNativeUsage(context.Context, []api.NativeUsageReport, int64, int64, bool) error {
	return context.Canceled
}
func (flowTestSink) ReportNativeFlows(context.Context, nativeflow.Batch) (nativeflow.Receipt, error) {
	return nativeflow.Receipt{}, context.Canceled
}

type halfCloseConn struct {
	net.Conn
	closedWrite bool
}

func (c *halfCloseConn) CloseWrite() error { c.closedWrite = true; return nil }

// A stream whose authority was revoked under the meter ends its flow revoked, and half-close still reaches the conn.
func TestRevocableConnEndsTheFlowRevoked(t *testing.T) {
	dir := t.TempDir()
	recorder, err := bandwidth.Open(filepath.Join(dir, "usage.json"), &flowTestSink{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	client, peer := net.Pipe()
	defer peer.Close()
	inner := &halfCloseConn{Conn: client}
	revoked := false
	conn := recorder.Wrap(revocableConn{Conn: inner, revoked: func() bool { return revoked }}, bandwidth.Binding{AccessSessionID: "as_1", StreamID: "s", Consumer: "private_http"}, func(string) bandwidth.Path { return bandwidth.Path{Mode: "direct"} })
	if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil || !inner.closedWrite {
		t.Fatalf("half-close did not reach the conn: %v", err)
	}
	revoked = true
	_ = conn.Close()
	_ = recorder.Close(context.Background()) // the sink refuses the usage report; the flow file is saved first
	saved, err := os.ReadFile(filepath.Join(dir, "usage-flows.json"))
	if err != nil || !strings.Contains(string(saved), `"close_reason":"revoked"`) {
		t.Fatalf("flow log %s, %v", saved, err)
	}
}
