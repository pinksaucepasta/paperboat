package main

import (
	"crypto/tls"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// An edge that starts while the server is in maintenance waits with the maintenance page instead of failing. Afterwards it
// serves, closes again within two heartbeats when maintenance goes on, asks for nothing but its heartbeat meanwhile, stays
// closed when the server is then gone, and opens again by itself.
func TestEdgeFollowsTheServersMaintenance(t *testing.T) {
	var asked atomic.Int64 // other requests than the heartbeat during maintenance
	refuse := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/nodes/heartbeat" {
			asked.Add(1)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"maintenance","message":"Paperboat is under maintenance.","request_id":"r"}}`)
	}
	fake := &readinessControl{t: t, answer: refuse}
	set := func(answer func(http.ResponseWriter, *http.Request)) {
		fake.mu.Lock()
		fake.answer = answer
		fake.mu.Unlock()
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: "edge.example.test"}}}
	page := func(deployment config.Deployment) (code, body string) {
		request, err := http.NewRequest(http.MethodGet, "https://"+deployment.PublicHTTPSListenAddress+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Host = "app.preview.example.test"
		request.Header.Set("Accept", "text/html")
		response, err := client.Do(request)
		if err != nil {
			return "", err.Error()
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		if response.Header.Get("X-Paperboat-Error") == maintenance.Code && (response.StatusCode != 503 || response.Header.Get("Retry-After") == "") {
			t.Fatalf("maintenance page = %d %v", response.StatusCode, response.Header)
		}
		return response.Header.Get("X-Paperboat-Error"), string(raw)
	}
	until := func(what string, deployment config.Deployment, closed bool) {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			code, body := page(deployment)
			if code == "" && strings.Contains(body, "connection refused") {
				// not listening yet
			} else if (code == maintenance.Code) == closed {
				if closed && !strings.Contains(body, maintenance.TunnelMessage) {
					t.Fatalf("%s: page = %s", what, body)
				}
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s: code %q, %.300s", what, code, body)
			}
		}
	}
	var stored string
	_, deployment := startEdgeAgainst(t, fake, func(cfg config.Config, deployment config.Deployment) {
		stored = filepath.Join(filepath.Dir(cfg.StatePath), "maintenance")
		until("starting during maintenance", deployment, true)
		set(nil)
	})
	until("after the first maintenance", deployment, false)
	set(refuse)
	until("maintenance goes on", deployment, true)
	if _, err := os.Stat(stored); err != nil {
		t.Fatalf("the state is not kept for a restart: %v", err)
	}
	asked.Store(0)
	time.Sleep(2500 * time.Millisecond)
	if n := asked.Load(); n > 1 { // one that was on its way
		t.Errorf("%d requests besides the heartbeat during maintenance", n)
	}
	set(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	time.Sleep(2500 * time.Millisecond)
	until("the server is switched off meanwhile", deployment, true)
	set(nil)
	until("maintenance ends", deployment, false)
	if _, err := os.Stat(stored); !os.IsNotExist(err) {
		t.Fatalf("the state stayed after the end: %v", err)
	}
}
