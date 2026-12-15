package runtime

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
)

func TestMCPGatesLookupFailsClosed(t *testing.T) {
	var gates mcpGates
	binding := nativeprivate.Binding{ResourceKind: "machine_service", AccessSessionID: "a", CLIClientSessionID: "c", TargetAddress: "127.0.0.1:8080", UserID: "u1"}
	ctx := server.WithNativeBinding(context.Background(), binding)

	if route := gates.lookup(context.Background(), binding.TargetAddress); route.Gated {
		t.Fatal("a dial without a binding was gated")
	}
	other := binding
	other.ResourceKind = "preview"
	if route := gates.lookup(server.WithNativeBinding(context.Background(), other), other.TargetAddress); route.Gated {
		t.Fatal("a preview dial was gated")
	}

	route := gates.lookup(ctx, binding.TargetAddress)
	if !route.Gated || route.Principal != "u1" {
		t.Fatal("a machine service with no authorization answer was not gated")
	}
	if _, ok := route.Policy(); ok {
		t.Fatal("a machine service with no authorization answer was let through")
	}

	if err := gates.store(binding, nil); err != nil {
		t.Fatal(err)
	}
	if route := gates.lookup(ctx, binding.TargetAddress); route.Gated || route.Track == nil {
		t.Fatal("a port that is no MCP server's was gated or not tracked")
	}

	if err := gates.store(binding, &mcpGateWire{ServerID: "mcp1", AllowedTools: []string{"read"}}); err != nil {
		t.Fatal(err)
	}
	route = gates.lookup(ctx, binding.TargetAddress)
	if current, ok := route.Policy(); !route.Gated || !ok || current.ServerID != "mcp1" || len(current.AllowedTools) != 1 {
		t.Fatalf("MCP gate %+v ok %v gated %v", current, ok, route.Gated)
	}
	gates.forget(binding)
	if _, ok := route.Policy(); ok {
		t.Fatal("a forgotten authorization still let requests through")
	}

	if err := gates.store(binding, &mcpGateWire{ServerID: ""}); err == nil {
		t.Fatal("a gate without a server id was stored")
	}
	if route := gates.lookup(ctx, "127.0.0.1:9"); !route.Gated {
		t.Fatal("a dial to another address than the binding's was not gated")
	}
}

func TestMCPGatesCloseRawBridgesWhenThePortBecomesAnMCPServer(t *testing.T) {
	var gates mcpGates
	binding := nativeprivate.Binding{ResourceKind: "machine_service", AccessSessionID: "a", CLIClientSessionID: "c", TargetAddress: "127.0.0.1:8080", UserID: "u1"}
	ctx := server.WithNativeBinding(context.Background(), binding)
	if err := gates.store(binding, nil); err != nil {
		t.Fatal(err)
	}
	route := gates.lookup(ctx, binding.TargetAddress)
	origin, peer := net.Pipe()
	defer peer.Close()
	bridge := route.Track(origin)

	if err := gates.store(binding, &mcpGateWire{ServerID: "mcp1"}); err != nil {
		t.Fatal(err)
	}
	_ = peer.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := peer.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("the raw bridge stayed open after its port became an MCP server's")
	}
	_ = bridge.Close()
	gates.mu.Lock()
	defer gates.mu.Unlock()
	if len(gates.raw) != 0 {
		t.Fatalf("closed bridges still tracked: %d", len(gates.raw))
	}
}
