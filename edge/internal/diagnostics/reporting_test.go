package diagnostics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/usage"
)

func TestReadinessAndMetricFollowTheReportingMode(t *testing.T) {
	for _, c := range []struct {
		name              string
		enabled, required bool
		status            int
		metric            string
	}{
		{"managed with DSN", true, true, http.StatusOK, "paperboat_reporting_enabled 1\n"},
		{"managed without DSN", false, true, http.StatusServiceUnavailable, "paperboat_reporting_enabled 0\n"},
		{"self-host without DSN", false, false, http.StatusOK, "paperboat_reporting_enabled 0\n"},
		{"self-host with DSN", true, false, http.StatusOK, "paperboat_reporting_enabled 1\n"},
	} {
		handler, err := NewHandler(Sources{
			Node: func() node.Snapshot { return node.Snapshot{Live: true, Ready: true} }, Manager: func() node.ManagerSnapshot { return node.ManagerSnapshot{} },
			Sessions: func() int { return 0 }, SessionRoutes: func() int { return 0 }, ActiveStreams: func() uint32 { return 0 }, RouteCount: func() int { return 0 },
			Usage:      func() usage.QueueStats { return usage.QueueStats{MaxReports: 1, MaxBytes: 1} },
			ControlErr: func() error { return nil }, RouteErr: func() error { return nil }, UsageErr: func() error { return nil },
			CarrierRunning: func() bool { return true }, Traffic: func() []usage.CounterRecord { return nil },
			ReportingEnabled: c.enabled, ReportingRequired: c.required,
		})
		if err != nil {
			t.Fatal(err)
		}
		get := func(path string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			return w
		}
		ready, metrics, live := get("/readyz"), get("/metrics").Body.String(), get("/livez")
		if ready.Code != c.status || strings.Contains(ready.Body.String(), `"reporting_unconfigured"`) != (c.status != http.StatusOK) {
			t.Fatalf("%s: readyz %d %s", c.name, ready.Code, ready.Body.String())
		}
		if !strings.Contains(metrics, c.metric) || live.Code != http.StatusOK {
			t.Fatalf("%s: livez %d metrics %s", c.name, live.Code, metrics)
		}
	}
}
