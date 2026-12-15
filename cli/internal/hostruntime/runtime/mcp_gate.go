package runtime

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/mcpgateway"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/mcpgate"
)

// mcpGateWire is the server's answer, with a machine-service authorization, when the port is an MCP server's.
type mcpGateWire struct {
	ServerID     string   `json:"server_id"`
	AllowedTools []string `json:"allowed_tools"`
}

const (
	mcpGateLifetime = 30 * time.Minute // longer than any lease poll interval; a live connection refreshes its entry
	mcpGateMax      = 4096
)

// mcpGates remembers, per authorized machine-service connection, the MCP gate the server answered with (nil: the port
// is no MCP server's). The private dial asks it for the connection it dials; a connection with no answer is refused,
// so a port the server calls an MCP server's is never reached around the gate.
type mcpGates struct {
	mu      sync.Mutex
	entries map[string]mcpGateEntry
}

type mcpGateEntry struct {
	gate *mcpgateway.Policy
	at   time.Time
}

func mcpGateKey(binding nativeprivate.Binding) string {
	return binding.AccessSessionID + "\x00" + binding.CLIClientSessionID + "\x00" + binding.TargetAddress
}

func (g *mcpGates) store(binding nativeprivate.Binding, wire *mcpGateWire) error {
	var gate *mcpgateway.Policy
	if wire != nil {
		if wire.ServerID == "" || mcpgate.ValidTools(wire.AllowedTools) != nil {
			return errors.New("machine service authority MCP gate invalid")
		}
		gate = &mcpgateway.Policy{ServerID: wire.ServerID, AllowedTools: wire.AllowedTools}
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.entries == nil {
		g.entries = map[string]mcpGateEntry{}
	}
	if len(g.entries) >= mcpGateMax {
		for key, entry := range g.entries {
			if now.Sub(entry.at) > mcpGateLifetime || len(g.entries) >= mcpGateMax {
				delete(g.entries, key)
			}
		}
	}
	g.entries[mcpGateKey(binding)] = mcpGateEntry{gate: gate, at: now}
	return nil
}

func (g *mcpGates) forget(binding nativeprivate.Binding) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.entries, mcpGateKey(binding))
}

func (g *mcpGates) current(key string) (mcpgateway.Policy, bool, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, ok := g.entries[key]
	if !ok || time.Since(entry.at) > mcpGateLifetime {
		return mcpgateway.Policy{}, false, false
	}
	if entry.gate == nil {
		return mcpgateway.Policy{}, false, true
	}
	return *entry.gate, true, true
}

// lookup is the private dial's mcpgateway.Lookup. Machine-service connections are gated by what their authorization
// said; one without an answer is refused (gated, policy never ok). Other private TCP (a preview or lazy policy of the
// machine's owner) passes unchanged.
func (g *mcpGates) lookup(ctx context.Context, address string) (func() (mcpgateway.Policy, bool), string, bool) {
	binding, ok := server.NativeBinding(ctx)
	if !ok || binding.ResourceKind != "machine_service" {
		return nil, "", false
	}
	if binding.TargetAddress != address {
		return func() (mcpgateway.Policy, bool) { return mcpgateway.Policy{}, false }, binding.UserID, true
	}
	key := mcpGateKey(binding)
	_, isMCP, known := g.current(key)
	if known && !isMCP {
		return nil, "", false
	}
	return func() (mcpgateway.Policy, bool) {
		policy, isMCP, known := g.current(key)
		return policy, known && isMCP
	}, binding.UserID, true
}
