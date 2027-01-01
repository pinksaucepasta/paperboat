//go:build unix

package nodelifecycle

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/derpquic"
)

// A relay that starts during maintenance waits for its end; one that runs closes with the server's answer, reports no
// failure, never fences itself, stays closed while nobody answers, and serves again with the next lease.
func TestRelayFollowsTheServersMaintenance(t *testing.T) {
	var mode atomic.Int32 // 0 serve, 1 maintenance, 2 no server behind the proxy
	mode.Store(1)
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"maintenance","message":"Paperboat is under maintenance.","request_id":"r"}}`)
			return
		case 2:
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var in struct {
			NodeID     string `json:"node_id"`
			Expected   uint64 `json:"expected_generation"`
			Generation uint64 `json:"node_generation"`
			Epoch      string `json:"process_epoch"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if r.URL.Path == "/v1/relay/nodes/start" {
			in.Generation = in.Expected + 1
		}
		_ = json.NewEncoder(w).Encode(Lease{NodeID: in.NodeID, Generation: in.Generation, ProcessEpoch: in.Epoch, ExpiresAt: time.Now().Add(10 * time.Second).Unix(), Revocations: []Revocation{}})
	}))
	defer api.Close()
	var failures atomic.Int32
	c, err := New(Config{URL: api.URL, HTTP: api.Client(), Credential: strings.Repeat("test", 16), NodeID: "relay", ExpectedGeneration: 1, StatePath: filepath.Join(t.TempDir(), "state"),
		ControlFailure: func(context.Context, string, error) { failures.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	time.AfterFunc(time.Second, func() { mode.Store(0) })
	lease, err := c.StartWhenServing(t.Context())
	if err != nil {
		t.Fatalf("start during maintenance: %v", err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	server, err := derpquic.NewServer(derpquic.Verifier{Issuer: "test", NodeID: "relay", NodeGeneration: lease.Generation, ProcessEpoch: lease.ProcessEpoch, Keys: map[string]ed25519.PublicKey{"test": pub}})
	if err != nil {
		t.Fatal(err)
	}
	observe := func(wantErr error, closed bool) {
		t.Helper()
		if err := c.Observe(t.Context(), server, false); !errors.Is(err, wantErr) || errors.Is(err, ErrFenced) {
			t.Fatalf("observation: %v, want %v and no fence", err, wantErr)
		}
		if server.InMaintenance() != closed || server.Snapshot().Draining {
			t.Fatalf("closed %t, want %t; draining %t", server.InMaintenance(), closed, server.Snapshot().Draining)
		}
	}
	observe(nil, false)
	mode.Store(1)
	observe(ErrMaintenance, true)
	if failures.Load() != 0 {
		t.Fatalf("maintenance was reported as %d failures", failures.Load())
	}
	mode.Store(2)
	observe(ErrControl, true)
	mode.Store(0)
	observe(nil, false)
}
