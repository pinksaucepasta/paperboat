package edgehttp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
)

func visitorErrors(samples []sharedmetrics.Sample, status, code string) uint64 {
	for _, sample := range samples {
		if sample.Name != edgetelemetry.MetricVisitorErrors {
			continue
		}
		got := map[string]string{}
		for _, label := range sample.Labels {
			got[label.Name] = label.Value
		}
		if got["status"] == status && got["code"] == code {
			return sample.Value
		}
	}
	return 0
}

// A refusal the edge answers is counted by its X-Paperboat-Error code; an unknown code is "other",
// a 5xx without one is "none", and an app's own 404 without a code is not counted.
func TestVisitorErrorsCountedByCode(t *testing.T) {
	producer, metrics, _ := newTestRequestTelemetry(t)
	serve := func(h http.HandlerFunc) {
		producer.Handler(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://edge.invalid/", nil))
	}
	serve(func(w http.ResponseWriter, r *http.Request) {
		writeRefusal(w, r, http.StatusForbidden, "ip_restricted", "Access restricted", "Your network doesn’t have access to this link. Ask the owner to allow your IP address.", 0)
	})
	serve(func(w http.ResponseWriter, r *http.Request) {
		writeRefusal(w, r, http.StatusServiceUnavailable, "PRIVATE alice@example.com", "t", "m", 0)
	})
	serve(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	serve(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	snapshot := metrics.Snapshot()
	for _, c := range []struct {
		status, code string
		want         uint64
	}{{"4xx", "ip_restricted", 1}, {"5xx", "other", 1}, {"5xx", "none", 1}, {"404", "none", 0}} {
		if got := visitorErrors(snapshot, c.status, c.code); got != c.want {
			t.Errorf("%s/%s = %d, want %d", c.status, c.code, got, c.want)
		}
	}
}
