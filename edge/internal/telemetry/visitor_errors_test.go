package telemetry

import "testing"

func TestVisitorErrorLabelsBounded(t *testing.T) {
	for _, c := range []struct {
		status      int
		code, class string
		label       string
		counted     bool
	}{
		{404, "preview_owner_offline", "404", "preview_owner_offline", true},
		{429, "edge_rate_limited", "4xx", "edge_rate_limited", true},
		{429, "browser_access_busy", "4xx", "browser_access_busy", true},
		{502, "origin_refused", "5xx", "origin_refused", true},
		{503, "route_unavailable", "5xx", "route_unavailable", true}, // #151
		{503, "host_offline", "5xx", "host_offline", true},
		{503, "activation_cooldown", "5xx", "activation_cooldown", true},
		{503, "203.0.113.7", "5xx", "other", true},
		{500, "", "5xx", "none", true},
		{404, "", "", "", false},
		{200, "ip_restricted", "", "", false},
	} {
		labels, ok := VisitorErrorLabels(c.status, c.code)
		if ok != c.counted || ok && (labels["status"] != c.class || labels["code"] != c.label) {
			t.Errorf("%d %q -> %v %v", c.status, c.code, labels, ok)
		}
	}
	m := NewMetrics()
	labels, _ := VisitorErrorLabels(502, "anything")
	if err := m.IncCounter(MetricVisitorErrors, labels); err != nil {
		t.Fatalf("descriptor rejects its own labels: %v", err)
	}
}
