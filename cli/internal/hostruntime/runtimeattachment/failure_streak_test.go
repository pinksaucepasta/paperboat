package runtimeattachment

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// A tunnel this machine cannot decode stays down: 1000 passes over it are one report (they were observations only),
// a pass that fetched nothing does not end the streak, and the pass after the set decodes is one recovery.
func TestEngineTunnelFailuresAreReportedOncePerStreak(t *testing.T) {
	var failed, recovered int
	t.Cleanup(errorreport.Install(nil))
	t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if f.SourceFile != "engine_tunnels.go" {
			return
		}
		if f.Outcome == "success" {
			recovered++
		} else {
			failed++
		}
	}))
	const tunnelID = "tunnel_streak"
	payload := `{"schema":"paperboat.tunnel/v1","kind":"tunnel_config_snapshot","tunnel_id":"` + tunnelID + `","generation":1,"name":"engine","desired_state":"paused","access_mode":"public","stable_endpoint":"https://brave-blue-beacon-0421.tunnel.example.test","stable_endpoint_id":"endpoint_123e4567-e89b-42d3-a456-426614174000","expires_at":null,"routes":[{"id":"route_streak","name":"default","protocol":"http","match_type":"catch_all","path_prefix":null,"origin_scheme":"http","origin_address":"127.0.0.1:9","preserve_host":true,"host_override":null,"tls_verification":"not_applicable","tls_server_name":null,"mtls_credential_reference":null,"connect_timeout_ms":10000,"idle_timeout_ms":90000,"max_concurrent_streams":16,"desired_state":"active"}]}`
	snapshot, err := hoststate.NewConfigSnapshot(tunnelID, 1, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	var broken atomic.Bool
	broken.Store(true)
	service := newRuntimeAttachmentTestService(t, roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		hash := snapshot.ContentHash
		if broken.Load() {
			hash = "sha256:not-this-configuration"
		}
		list := []runtimewire.EngineTunnel{{TunnelID: tunnelID, EdgeNodeIDs: []string{"edge-test"}, ConfigGeneration: 1, ConfigContentHash: hash, Snapshot: json.RawMessage(snapshot.Payload)}}
		body, _ := json.Marshal(map[string]any{"data": map[string]any{"tunnels": list}})
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	}))
	engine := &EngineTunnels{Service: service, Forwarder: tunnelmanager.OriginStreamForwarder{Transport: &tunnelmanager.OriginHTTPTransport{}}, Prober: tunnelmanager.NetworkOriginProber{}, Keeper: testKeeper(t, nil)}
	defer engine.stopAll()
	var fetch engineFetch
	for range 1000 {
		fetch.ask()
		engine.pass(t.Context(), &fetch, true, nil)
	}
	engine.pass(t.Context(), &fetch, true, nil) // fetches nothing: the set is still undecodable
	if failed != 1 || recovered != 0 {
		t.Fatalf("1000 undecodable passes: %d failures, %d recoveries reported; want 1 and 0", failed, recovered)
	}
	broken.Store(false)
	fetch.ask()
	engine.pass(t.Context(), &fetch, true, nil)
	engine.pass(t.Context(), &fetch, true, nil)
	if failed != 1 || recovered != 1 {
		t.Fatalf("after the set decoded: %d failures, %d recoveries; want 1 and 1", failed, recovered)
	}
}
