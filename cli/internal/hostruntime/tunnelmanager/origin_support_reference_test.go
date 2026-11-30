package tunnelmanager

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

func captureOriginDiagnostics(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	prior := originDiagnosticLogger
	originDiagnosticLogger = slog.New(supportReferenceHandler{slog.NewTextHandler(&output, nil)})
	t.Cleanup(func() { originDiagnosticLogger = prior })
	return &output
}

// A stream the edge opened with a support reference logs that reference on
// every line about it, the same one the edge logged for the request.
func TestOriginStreamLinesCarryEdgeSupportReference(t *testing.T) {
	output := captureOriginDiagnostics(t)
	decision, open := browserDecisionFixture(time.Now().UTC())
	open.SupportReference = supportref.New()
	route := hoststate.TunnelConfigRoute{ID: decision.Binding.RouteID, Protocol: "http", OriginScheme: "http", OriginAddress: decision.Binding.OriginAddress, TLSVerification: "not_applicable"}
	forward := OriginStreamForwarder{IngressAuthority: func(context.Context, connectorprotocol.StreamOpen, connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
		return decision, nil
	}}
	input, stream := net.Pipe()
	defer stream.Close()
	go func() { _, _ = input.Write([]byte("not a decision\n")); _ = input.Close() }()
	// serve derives each stream's context exactly like this.
	streamCtx := supportref.WithContext(t.Context(), open.SupportReference)
	if _, _, err := forward.admitIngress(streamCtx, stream, open, route); err == nil {
		t.Fatal("ingress admitted")
	}
	logOriginStreamFailure(streamCtx, "http_read", io.ErrUnexpectedEOF)
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) < 2 {
		t.Fatalf("log = %q", output.String())
	}
	for _, line := range lines {
		if !strings.Contains(line, "support_reference="+open.SupportReference) {
			t.Fatalf("line without the stream's reference: %q", line)
		}
	}
}

// A stream from an older edge has no reference: lines are as before.
func TestOriginStreamLinesWithoutReferenceUnchanged(t *testing.T) {
	output := captureOriginDiagnostics(t)
	logOriginStreamFailure(supportref.WithContext(t.Context(), ""), "http_read", io.ErrUnexpectedEOF)
	if strings.Contains(output.String(), "support_reference") || !strings.Contains(output.String(), "stage=http_read code=unexpected_eof") {
		t.Fatalf("log = %q", output.String())
	}
}
