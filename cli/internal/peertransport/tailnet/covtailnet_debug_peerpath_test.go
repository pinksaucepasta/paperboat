package tailnet

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/mesh"
)

// DebugPeerPath must never hand out magicsock state for a peer the authority
// does not currently admit: no usable authority and a foreign endpoint get the
// gate text naming the refusal, an admitted peer with no running engine gets
// the no-engine gate, and only an admitted peer with an engine reaches the
// engine's own (here never-started, so "no engine") answer.
func TestCovTailnetDebugPeerPathAdmissionGate(t *testing.T) {
	a, cfg, priv, _ := networkTestAuthority(t)
	if got := a.DebugPeerPath("machine_test"); got != "no engine for machine_test: peer network authority is invalid" {
		t.Fatalf("unconfigured authority DebugPeerPath = %q, want the ErrAuthority gate text", got)
	}
	if err := a.Apply(t.Context(), networkToken(t, priv, cfg)); err != nil {
		t.Fatal(err)
	}
	if got := a.DebugPeerPath("foreign_test"); got != "no engine for foreign_test: virtual UDP requires explicit peer and port admission" {
		t.Fatalf("foreign endpoint DebugPeerPath = %q, want the ErrAdmission gate text", got)
	}
	if got := a.DebugPeerPath("machine_test"); got != "no engine for machine_test: <nil>" {
		t.Fatalf("admitted peer without an engine DebugPeerPath = %q, want the no-engine gate", got)
	}

	covTailnetSetEngines(t, a, &mesh.Server{}, nil)
	if got := a.DebugPeerPath("machine_test"); got != "no engine" {
		t.Fatalf("admitted peer with a never-started client engine DebugPeerPath = %q, want the engine answer", got)
	}

	covTailnetSetEngines(t, a, nil, &mesh.Server{})
	if got := a.DebugPeerPath("machine_test"); got != "no engine" {
		t.Fatalf("admitted peer with a never-started server engine DebugPeerPath = %q, want the engine answer", got)
	}
}
