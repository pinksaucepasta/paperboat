package runtime

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// The console and an agent always name the workspace of the tunnel they ask a machine for; the machine's client is bound to none.
func TestATunnelAskedOfThisMachineIsMadeInItsWorkspace(t *testing.T) {
	var query, body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in clientapi.TunnelCreateInput
		if r.URL.Path != "/v1/tunnels" || json.NewDecoder(r.Body).Decode(&in) != nil {
			t.Errorf("asked %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get(tunnelv1.AskedByHeader) != "asked-with" {
			t.Errorf("the person who asked was not passed on")
		}
		query, body = r.URL.Query().Get("workspace"), in.Workspace
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"tunnel_limit_reached","message":"no more"}}`))
	}))
	defer server.Close()
	create := createTunnelFor(clientapi.New(server.URL, clientconfig.Credential{AccessToken: "token"}, server.Client()))
	for _, workspace := range []string{"personal", "acme"} {
		query, body = "", ""
		_, err := create(t.Context(), clientapi.TunnelCreateInput{
			Workspace: workspace, Name: "demo", AccessMode: "private",
			Origin: clientapi.TunnelOriginInput{Scheme: "http", Address: "127.0.0.1:8080"},
		}, "create_1", "asked-with")
		var refused *clientapi.APIError
		if !errors.As(err, &refused) || refused.Code != "tunnel_limit_reached" {
			t.Fatalf("%s: the server was not asked: %v", workspace, err)
		}
		if query != workspace || body != workspace {
			t.Errorf("%s: asked with workspace %q in the address and %q in the body", workspace, query, body)
		}
	}
}
