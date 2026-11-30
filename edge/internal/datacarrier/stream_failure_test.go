package datacarrier

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"

	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestFailedCarrierStreamIsLoggedOnce(t *testing.T) {
	previous := streamFailures
	streamFailures = reporting.NewStreamFailureLog()
	var output bytes.Buffer
	restore := edgetelemetry.CaptureLog(&output)
	t.Cleanup(func() { restore(); streamFailures = previous })
	producer, _, _ := newTestCarrierTelemetry(t)
	end := func(info StreamInfo, cause error, cancelFirst bool) []map[string]any {
		output.Reset()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		local, remote := net.Pipe()
		defer remote.Close()
		var raw io.ReadWriteCloser = local
		if cause != nil {
			raw = &carrierCloseCause{ReadWriteCloser: local, cause: cause}
		}
		stream := producer.WrapStream(ctx, raw, info)
		go func() { _, _ = io.ReadFull(remote, make([]byte, 3)) }()
		if _, err := stream.Write([]byte("abc")); err != nil {
			t.Fatal(err)
		}
		if cancelFirst {
			_ = stream.CloseWithReason("client")
		}
		_ = stream.Close()
		_ = stream.Close()
		var lines []map[string]any
		for _, raw := range strings.Split(output.String(), "\n") {
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == reporting.StreamFailedMessage {
				lines = append(lines, line)
			}
		}
		return lines
	}
	info := StreamInfo{ReadDirection: "ingress", WriteDirection: "egress", Kind: "carrier"}
	lines := end(info, syscall.EIO, false)
	if len(lines) != 1 {
		t.Fatalf("failed-stream lines = %v", lines)
	}
	for key, want := range map[string]any{"level": "WARN", "stream": "carrier", "route_id": "route_1", "reason": "close_error", "bytes_out": float64(3), "bytes_in": float64(0), "kind": "carrier"} {
		if lines[0][key] != want {
			t.Fatalf("%s = %v, want %v (line %v)", key, lines[0][key], want, lines[0])
		}
	}
	owned := info
	owned.VisitorOwned = true
	for name, lines := range map[string][]map[string]any{
		"clean":          end(info, nil, false),
		"canceled":       end(info, nil, true),
		"visitor's line": end(owned, syscall.EIO, false),
	} {
		if len(lines) != 0 {
			t.Fatalf("%s end logged: %v", name, lines)
		}
	}
}
