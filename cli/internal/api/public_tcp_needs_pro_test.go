package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// R7 b: a Free public TCP tunnel is refused in the preview/tunnel error schema with the plan and limit as details
// (server httpapi writePreviewTunnelLimitReached, TestPublicTCPOnFreeNeedsPro). pb must print "Public TCP tunnels
// need Pro", not the generic plan-limit text it printed while the server sent no details.
func TestCreateTunnelOnFreePublicTCPSaysNeedsPro(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"schema":"paperboat.preview-tunnel/v1","kind":"error","code":"public_tcp_limit_reached","component":"control","message":"Public TCP tunnels need Pro. Or run them on your own edge: self-hosted edges have no plan limits (`+"`pb edge --help`"+`). To reach the port privately from your own machines, use the machine's private address (`+"`pb resolve <machine>`"+` shows its 127.100.x.y address). No resource was created.","outcome":"unchanged","retryable":false,"repair_action":"upgrade_plan","details":{"kind":"public_tcp","plan":"free","limit":0,"used":0}}}`)
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	_, err := client.CreateTunnelV1(context.Background(), TunnelCreateInput{Name: "demo", AccessMode: "public", Origin: TunnelOriginInput{Scheme: "tcp", Address: "127.0.0.1:5432"}}, "create_1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "public_tcp_limit_reached" {
		t.Fatalf("err = %v", err)
	}
	if !strings.HasPrefix(apiErr.Message, strings.TrimSuffix(PublicTCPNeedsPro, ".")) {
		t.Fatalf("message = %q", apiErr.Message)
	}
}
