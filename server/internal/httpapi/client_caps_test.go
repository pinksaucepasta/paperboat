package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	"github.com/pinksaucepasta/paperboat/shared/clientcaps"
)

func TestClientCapsServesCentralValues(t *testing.T) {
	limits.SetClientForTest(t, func(c *clientcaps.Caps) { c.RecipeTunnels = 3 })
	rec := httptest.NewRecorder()
	clientCaps(rec, httptest.NewRequest(http.MethodGet, clientcaps.Path, nil))
	var body struct {
		Data clientcaps.Caps `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	want := clientcaps.Default()
	want.RecipeTunnels = 3
	if body.Data != want {
		t.Fatalf("caps = %+v, want %+v", body.Data, want)
	}
	if limits.Default(limits.Free) == (limits.Limits{}) || clientcaps.Merge(body.Data) != want {
		t.Fatal("served caps must survive the client merge unchanged")
	}
}
