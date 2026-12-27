package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// Usage stopped at the first 200 resources: every page is read, and the totals stay those of the first.
func TestUsageReadsEveryResource(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offset, next, rows := r.URL.Query().Get("offset"), any(200), 200
		if offset == "200" {
			next, rows = nil, 1
		}
		writeData(w, http.StatusOK, map[string]any{"totals": map[string]any{"upload_bytes": 7}, "items": make([]UsageResource, rows), "series": []any{}, "pagination": map[string]any{"next_offset": next}})
	}))
	defer server.Close()
	usage, err := New(server.URL, config.Credential{}, server.Client()).Usage(t.Context(), time.Now().Add(-time.Hour), time.Now(), "")
	if err != nil || len(usage.Resources) != 201 || usage.Totals.Upload != 7 {
		t.Fatalf("resources=%d totals=%+v err=%v", len(usage.Resources), usage.Totals, err)
	}
}
