package tailnet

import (
	"crypto/ed25519"
	"net/netip"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
	"tailscale.com/types/key"
)

type covTailnetPeerPathsCall struct {
	engine *mesh.Server
	keys   []key.NodePublic
}

// covTailnetInstallEnginePeerPaths replaces the engine status read with a canned
// answer honoring the real contract (only requested keys are reported), records
// every call, and restores the real read at cleanup.
func covTailnetInstallEnginePeerPaths(t *testing.T, canned map[key.NodePublic]string) *[]covTailnetPeerPathsCall {
	t.Helper()
	calls := &[]covTailnetPeerPathsCall{}
	previous := enginePeerPaths
	enginePeerPaths = func(engine *mesh.Server, keys []key.NodePublic) map[key.NodePublic]string {
		*calls = append(*calls, covTailnetPeerPathsCall{engine: engine, keys: append([]key.NodePublic(nil), keys...)})
		paths := make(map[key.NodePublic]string, len(keys))
		for _, public := range keys {
			if path, ok := canned[public]; ok {
				paths[public] = path
			}
		}
		return paths
	}
	t.Cleanup(func() { enginePeerPaths = previous })
	return calls
}

// covTailnetAppliedAuthority is networkTestAuthority with its configuration
// applied; with twoPeers it adds machine_two. It also returns the peers' parsed
// WireGuard keys (the second is zero for one peer).
func covTailnetAppliedAuthority(t *testing.T, twoPeers bool) (*Authority, NetworkConfiguration, ed25519.PrivateKey, key.NodePublic, key.NodePublic) {
	t.Helper()
	a, cfg, priv, _ := networkTestAuthority(t)
	if twoPeers {
		peer := networkTestBinding("machine", "machine_two", "fd7a:115c:a1e0::3", key.NewNode())
		cfg.Peers = append(cfg.Peers, NetworkPeer{Identity: peer, Scopes: append([]NetworkScope(nil), cfg.Peers[0].Scopes...)})
	}
	if err := a.Apply(t.Context(), networkToken(t, priv, cfg)); err != nil {
		t.Fatal(err)
	}
	pub1, err := publicKey(cfg.Peers[0].Identity.WireGuardPublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var pub2 key.NodePublic
	if twoPeers {
		if pub2, err = publicKey(cfg.Peers[1].Identity.WireGuardPublicKey); err != nil {
			t.Fatal(err)
		}
	}
	return a, cfg, priv, pub1, pub2
}

// covTailnetEngine is a never-started engine with a valid identity, so it is safe
// to install before an Apply (which replaces its allowed peers through the
// not-started path) and distinctive by pointer.
func covTailnetEngine() *mesh.Server {
	return &mesh.Server{Key: key.NewNode(), LocalAddr: netip.MustParseAddr("fd7a:115c:a1e0::30"), AllowedPeers: map[key.NodePublic]netip.Addr{}, Logf: func(string, ...any) {}}
}

func covTailnetSetEngines(t *testing.T, a *Authority, client, server *mesh.Server) {
	t.Helper()
	a.mu.Lock()
	a.clientEngine = client
	if server != nil {
		a.server = &UDPServer{server: server, done: make(chan struct{})}
	}
	a.mu.Unlock()
	t.Cleanup(func() {
		a.mu.Lock()
		a.clientEngine = nil
		a.server = nil
		a.mu.Unlock()
	})
}

func covTailnetAssertKeys(t *testing.T, got []key.NodePublic, want ...key.NodePublic) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("engine keys = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("engine keys = %v, want %v", got, want)
		}
	}
}

// The producer mapping: the client engine (preferred over the server engine) is
// asked once for every peer with a parseable key, and its per-key paths come back
// keyed by endpoint ID. A peer whose key no longer parses is not asked about.
func TestCovTailnetPeerPathsMapsEnginePathsByEndpointID(t *testing.T) {
	a, _, _, pub1, pub2 := covTailnetAppliedAuthority(t, true)
	clientEngine := covTailnetEngine()
	covTailnetSetEngines(t, a, clientEngine, covTailnetEngine())
	calls := covTailnetInstallEnginePeerPaths(t, map[key.NodePublic]string{pub1: "direct", pub2: "regional_relay"})

	paths := a.PeerPaths()
	if len(paths) != 2 || paths["machine_test"] != "direct" || paths["machine_two"] != "regional_relay" {
		t.Fatalf("PeerPaths = %v, want machine_test=direct machine_two=regional_relay", paths)
	}
	if len(*calls) != 1 {
		t.Fatalf("engine PeerPaths calls = %d, want 1", len(*calls))
	}
	if (*calls)[0].engine != clientEngine {
		t.Fatal("PeerPaths used the server engine instead of the client engine")
	}
	covTailnetAssertKeys(t, (*calls)[0].keys, pub1, pub2)

	a.mu.Lock()
	a.current.Peers[1].Identity.WireGuardPublicKey = "short"
	a.mu.Unlock()
	paths = a.PeerPaths()
	if len(paths) != 1 || paths["machine_test"] != "direct" {
		t.Fatalf("PeerPaths with a corrupt peer key = %v, want only machine_test=direct", paths)
	}
	if len(*calls) != 2 {
		t.Fatalf("engine PeerPaths calls = %d, want 2", len(*calls))
	}
	covTailnetAssertKeys(t, (*calls)[1].keys, pub1)
}

func TestCovTailnetPeerPathsEmptyWithoutUsableAuthorityOrEngine(t *testing.T) {
	t.Run("server engine fallback", func(t *testing.T) {
		a, _, _, pub1, _ := covTailnetAppliedAuthority(t, false)
		serverEngine := covTailnetEngine()
		covTailnetSetEngines(t, a, nil, serverEngine)
		calls := covTailnetInstallEnginePeerPaths(t, map[key.NodePublic]string{pub1: "regional_relay"})

		paths := a.PeerPaths()
		if len(paths) != 1 || paths["machine_test"] != "regional_relay" {
			t.Fatalf("PeerPaths = %v, want machine_test=regional_relay", paths)
		}
		if len(*calls) != 1 || (*calls)[0].engine != serverEngine {
			t.Fatal("PeerPaths did not use the server engine")
		}
		covTailnetAssertKeys(t, (*calls)[0].keys, pub1)
	})

	t.Run("no engine", func(t *testing.T) {
		a, _, _, pub1, _ := covTailnetAppliedAuthority(t, false)
		calls := covTailnetInstallEnginePeerPaths(t, map[key.NodePublic]string{pub1: "direct"})

		if paths := a.PeerPaths(); len(paths) != 0 {
			t.Fatalf("PeerPaths without an engine = %v, want empty", paths)
		}
		if len(*calls) != 0 {
			t.Fatalf("engine PeerPaths calls = %d, want 0 without an engine", len(*calls))
		}
	})

	t.Run("unusable authority", func(t *testing.T) {
		a, _, _, _ := networkTestAuthority(t)
		covTailnetSetEngines(t, a, covTailnetEngine(), nil)
		calls := covTailnetInstallEnginePeerPaths(t, map[key.NodePublic]string{})

		if paths := a.PeerPaths(); len(paths) != 0 {
			t.Fatalf("PeerPaths without usable authority = %v, want empty", paths)
		}
		if len(*calls) != 0 {
			t.Fatalf("engine PeerPaths calls = %d, want 0 without usable authority", len(*calls))
		}
	})

	t.Run("revoked peers", func(t *testing.T) {
		a, cfg, priv, pub1, _ := covTailnetAppliedAuthority(t, false)
		covTailnetSetEngines(t, a, covTailnetEngine(), nil)
		calls := covTailnetInstallEnginePeerPaths(t, map[key.NodePublic]string{pub1: "direct"})

		cfg.Generation++
		cfg.Peers = nil
		if err := a.Apply(t.Context(), networkToken(t, priv, cfg)); err != nil {
			t.Fatal(err)
		}
		if paths := a.PeerPaths(); len(paths) != 0 {
			t.Fatalf("PeerPaths after revocation = %v, want empty", paths)
		}
		if len(*calls) != 1 {
			t.Fatalf("engine PeerPaths calls = %d, want 1", len(*calls))
		}
		covTailnetAssertKeys(t, (*calls)[0].keys)
	})
}
