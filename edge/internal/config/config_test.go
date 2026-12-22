package config

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/edgeerrors"
)

func TestParseRestrictiveConfiguration(t *testing.T) {
	cfg, err := Parse([]string{"--node-id=edge_test_01", "--health-address=127.0.0.1:19090"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NodeID != "edge_test_01" || cfg.EdgePool != "default" || cfg.RelayID != "edge_test_01" || cfg.RelayRegion != "default" || cfg.RelayName != "default" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestParseExplicitRelayMetadata(t *testing.T) {
	cfg, err := Parse([]string{"--node-id=pprbt-mumbai", "--edge-pool=default", "--relay-id=pprbt-mumbai", "--relay-region=mumbai", "--relay-name= Mumbai "})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RelayID != "pprbt-mumbai" || cfg.RelayRegion != "mumbai" || cfg.RelayName != "Mumbai" {
		t.Fatalf("unexpected relay metadata: %+v", cfg)
	}
}

func TestParseRejectsUnsafeConfiguration(t *testing.T) {
	tests := [][]string{
		{},
		{"--node-id=edge_test_01", "--health-address=0.0.0.0:7278"},
		{"--node-id=edge_test_01", "--health-address=localhost:7278"},
		{"--node-id=edge_test_01", "--shutdown-timeout=0"},
		{"--node-id=edge_test_01", "--relay-region=Not-A-Region"},
		{"--node-id=edge_test_01", "--relay-name=line\nbreak"},
		{"--node-id=edge_test_01", "positional"},
	}
	for _, args := range tests {
		_, err := Parse(args)
		if err == nil {
			t.Fatalf("Parse(%q) succeeded", args)
		}
		var typed *edgeerrors.Error
		if !errors.As(err, &typed) || typed.Code != edgeerrors.CodeConfigInvalid {
			t.Fatalf("Parse(%q) error = %v", args, err)
		}
	}
}

// The name a visitor sees: a global node's server name (<region>-<label>, the first label of its advertised host), a
// self-hosted node's installation name; never the internal node id.
func TestNodeName(t *testing.T) {
	cfg := Config{NodeID: "node_11111111-2222-4333-8444-555555555555", RelayRegion: "europe", RelayName: "helsinki-1"}
	if got := NodeName(cfg, Deployment{ConnectorAdvertiseHost: "europe-helsinki-1.example.test"}); got != "europe-helsinki-1" {
		t.Fatalf("global node named %q, want europe-helsinki-1", got)
	}
	if got := NodeName(cfg, Deployment{SelfHosted: true, ConnectorAdvertiseHost: "edge.corp.example.test"}); got != "helsinki-1" {
		t.Fatalf("self-hosted node named %q, want its installation name helsinki-1", got)
	}
	if got := NodeName(Config{RelayName: "Friends\u2019 relay\x1b"}, Deployment{SelfHosted: true}); got != "Friends relay" {
		t.Fatalf("self-hosted free-text name %q, want its printable ASCII", got)
	}
	if got := NodeName(cfg, Deployment{ConnectorAdvertiseHost: "203.0.113.10"}); got != "" {
		t.Fatalf("an address named the node %q", got)
	}
}
