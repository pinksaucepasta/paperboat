package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
)

type fakeStatusNodes struct {
	nodes []controlplane.StatusNode
	err   error
}

func (f fakeStatusNodes) ListStatusNodes(context.Context) ([]controlplane.StatusNode, error) {
	return f.nodes, f.err
}

func (f fakeStatusNodes) ListStatusMachines(context.Context) ([]controlplane.StatusMachine, error) {
	return []controlplane.StatusMachine{{ID: "eu-1", Name: "Europe", Nodes: []string{"eu-1"}, AgeSeconds: 30, Usage: []byte(`{"memory":40}`)}}, nil
}

func (fakeStatusNodes) StatusCounts(context.Context) (map[string]int64, error) {
	return map[string]int64{"unsent_mail": 2}, nil
}

func TestStatusNodesRouteNeedsItsOwnToken(t *testing.T) {
	token := strings.Repeat("s", 32)
	get := func(mux *http.ServeMux, auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/v1/operations/status/nodes", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	mux := http.NewServeMux()
	registerStatusNodesRoute(mux, token, fakeStatusNodes{nodes: []controlplane.StatusNode{{ID: "eu-1", Role: "relay", Host: "h.example.test", TCPPort: 443}}}, fakeStatusNodes{})
	for _, bad := range []string{"", "Bearer ", "Bearer wrong", "Bearer " + token + "x", "Basic " + token} {
		if w := get(mux, bad); w.Code != http.StatusUnauthorized {
			t.Fatalf("auth %q: %d", bad, w.Code)
		}
	}
	w := get(mux, "Bearer "+token)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"eu-1"`) || !strings.Contains(w.Body.String(), `"usage":{"memory":40}`) || !strings.Contains(w.Body.String(), `"counts":{"unsent_mail":2}`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("authorized: %d %s", w.Code, w.Body.String())
	}
	failing := http.NewServeMux()
	registerStatusNodesRoute(failing, token, fakeStatusNodes{err: errors.New("db down")}, fakeStatusNodes{})
	if w := get(failing, "Bearer "+token); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "db down") {
		t.Fatalf("failure: %d %s", w.Code, w.Body.String())
	}
	none := http.NewServeMux() // no token configured: the route does not exist
	registerStatusNodesRoute(none, "", fakeStatusNodes{}, fakeStatusNodes{})
	if w := get(none, "Bearer "+token); w.Code != http.StatusNotFound {
		t.Fatalf("unconfigured: %d", w.Code)
	}
}
