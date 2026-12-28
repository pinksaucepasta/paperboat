//go:build darwin || linux

package localapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
)

func TestMeasureOverOwnerSocket(t *testing.T) {
	socket := filepath.Join(localAPITestDir(t), "measure.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		Measure: func(_ context.Context, nodes []netlatency.Target) []netlatency.Measurement {
			return []netlatency.Measurement{{NodeID: nodes[0].NodeID, RTTMillis: 7}}
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	times, err := client.Measure(ctx, []netlatency.Target{{NodeID: "node_a", Address: "192.0.2.1:443"}})
	if err != nil || !slices.Equal(times, []netlatency.Measurement{{NodeID: "node_a", RTTMillis: 7}}) {
		t.Fatalf("times %v, %v", times, err)
	}
	tooMany := `{"nodes":[` + strings.TrimSuffix(strings.Repeat(`{"node_id":"a","address":"192.0.2.1:1"},`, netlatency.MaxTargets+1), ",") + `]}`
	for _, body := range []string{``, `{"nodes":[]}`, `{"nodes":[{"node_id":"a","address":"192.0.2.1"}]}`, `{"nodes":[{"node_id":"","address":"192.0.2.1:1"}]}`, `{"nodes":[{"node_id":"a","address":"192.0.2.1:1"}],"more":1}`, tooMany} {
		recorder := httptest.NewRecorder()
		server.measure(recorder, httptest.NewRequest(http.MethodPost, "/v1/measure", strings.NewReader(body)), "request")
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%.60s: status %d", body, recorder.Code)
		}
	}
	// Only the owner's own processes make this machine dial an address.
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/measure", strings.NewReader(`{"nodes":[{"node_id":"a","address":"192.0.2.1:1"}]}`))
	server.handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Errorf("without a verified peer: status %d", recorder.Code)
	}
}
