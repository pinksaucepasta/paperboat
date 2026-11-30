package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The real edge's private HTTP listener in both modes. In each, startReadinessEdge returns only after the control plane
// saw a ready node: a missing DSN changes this listener's answer, never what the edge tells the server.
func TestEdgeReadyzOverHTTPFollowsTheReportingRequirement(t *testing.T) {
	for _, c := range []struct {
		name, required string
		status         int
		reason         string
	}{
		{"managed without DSN", "1", http.StatusServiceUnavailable, `"failure_codes":["reporting_unconfigured"]`},
		{"self-host without DSN", "", http.StatusOK, `"node":`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("PAPERBOAT_REPORTING_REQUIRED", c.required)
			cfg := startReadinessEdge(t)
			get := func(path string) (int, string) {
				response, err := http.Get("http://" + cfg.HealthAddress + path)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
				if err != nil {
					t.Fatal(err)
				}
				return response.StatusCode, string(body)
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				status, body := get("/readyz")
				if status == c.status && strings.Contains(body, c.reason) && strings.Contains(body, "reporting_unconfigured") == (c.required == "1") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("readyz = %d %s", status, body)
				}
				time.Sleep(50 * time.Millisecond)
			}
			if _, metrics := get("/metrics"); !strings.Contains(metrics, "paperboat_reporting_enabled 0\n") {
				t.Fatalf("metrics = %s", metrics)
			}
		})
	}
}
