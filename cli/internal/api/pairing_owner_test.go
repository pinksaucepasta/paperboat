package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// POST /v1/machines/pairings/owner answers only for a pending token; its three refusals say what to do next.
func TestPairingOwnerRefusalsSayWhatToDo(t *testing.T) {
	for code, status := range map[string]int{"enrollment_token_used": 409, "enrollment_token_expired": 410, "enrollment_token_invalid": 400} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"refused"}}`))
		}))
		_, err := PairingOwner(t.Context(), server.URL, "pbe_token", false, server.Client())
		server.Close()
		if err == nil || !strings.Contains(err.Error(), "Create a new one with Add machine") {
			t.Fatalf("%s: %v", code, err)
		}
	}
}
