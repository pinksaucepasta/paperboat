package runtime

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
)

func TestMCPGatesLookupFailsClosed(t *testing.T) {
	var gates mcpGates
	binding := nativeprivate.Binding{ResourceKind: "machine_service", AccessSessionID: "a", CLIClientSessionID: "c", TargetAddress: "127.0.0.1:8080", UserID: "u1"}
	ctx := server.WithNativeBinding(context.Background(), binding)

	if _, _, gated := gates.lookup(context.Background(), binding.TargetAddress); gated {
		t.Fatal("a dial without a binding was gated")
	}
	other := binding
	other.ResourceKind = "preview"
	if _, _, gated := gates.lookup(server.WithNativeBinding(context.Background(), other), other.TargetAddress); gated {
		t.Fatal("a preview dial was gated")
	}

	policy, principal, gated := gates.lookup(ctx, binding.TargetAddress)
	if !gated || principal != "u1" {
		t.Fatal("a machine service with no authorization answer was not gated")
	}
	if _, ok := policy(); ok {
		t.Fatal("a machine service with no authorization answer was let through")
	}

	if err := gates.store(binding, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, gated := gates.lookup(ctx, binding.TargetAddress); gated {
		t.Fatal("a port that is no MCP server's was gated")
	}

	if err := gates.store(binding, &mcpGateWire{ServerID: "mcp1", AllowedTools: []string{"read"}}); err != nil {
		t.Fatal(err)
	}
	policy, _, gated = gates.lookup(ctx, binding.TargetAddress)
	if current, ok := policy(); !gated || !ok || current.ServerID != "mcp1" || len(current.AllowedTools) != 1 {
		t.Fatalf("MCP gate %+v ok %v gated %v", current, ok, gated)
	}
	gates.forget(binding)
	if _, ok := policy(); ok {
		t.Fatal("a forgotten authorization still let requests through")
	}

	if err := gates.store(binding, &mcpGateWire{ServerID: ""}); err == nil {
		t.Fatal("a gate without a server id was stored")
	}
	if _, _, gated := gates.lookup(ctx, "127.0.0.1:9"); !gated {
		t.Fatal("a dial to another address than the binding's was not gated")
	}
}
