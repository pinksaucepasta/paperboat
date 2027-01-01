//go:build linux

package appcore

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func refuseForMaintenance(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "120")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":{"code":"maintenance","message":"x","details":{"text":"Moving the database.","expected_end":"2999-01-01T12:00:00Z"}}}`)
}

// Maintenance is the app's state: told with its end and text, one request until the wait is over, and gone by itself
// with the lists read again.
func TestMaintenanceIsTheAppsState(t *testing.T) {
	var on atomic.Bool
	var asked atomic.Int32
	on.Store(true)
	c, p := apiCore(t, func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		if on.Load() {
			refuseForMaintenance(w)
			return
		}
		_, _ = io.WriteString(w, `{"data":{}}`)
	})
	c.http.Transport = c.serverTransport(c.http.Transport, "api.example.test")
	now := time.Now()
	c.brake.Now = func() time.Time { return now }

	for range 2 {
		if code := callCode(c, "workspaces.list", "{}"); code != "maintenance" {
			t.Fatalf("workspaces.list = %q", code)
		}
	}
	if got := asked.Load(); got != 1 {
		t.Fatalf("the server was asked %d times", got)
	}
	told := waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "maintenance" })
	if told["on"] != true || told["text"] != "Moving the database." || told["expectedEnd"] != "2999-01-01T12:00:00Z" {
		t.Fatalf("event = %v", told)
	}

	on.Store(false)
	now = now.Add(10 * time.Second)
	c.askMaintenance(c.lifetime) // what opening the app does
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "maintenance" && e["on"] == false })
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "data.changed" })
}

// heardPlatform notes whether the brake already held when the app was told that maintenance is on.
type heardPlatform struct {
	Platform
	heard func(string)
}

func (p heardPlatform) Event(line string) {
	p.heard(line)
	p.Platform.Event(line)
}

// The app hears "on" only once requests are held, so opening it then cannot find nothing held and say it is over.
func TestMaintenanceIsHeldWhenTheAppHearsOfIt(t *testing.T) {
	c, _ := apiCore(t, func(w http.ResponseWriter, _ *http.Request) { refuseForMaintenance(w) })
	c.http.Transport = c.serverTransport(c.http.Transport, "api.example.test")
	var told, held atomic.Int32
	c.platform = heardPlatform{c.platform, func(line string) {
		if strings.Contains(line, `"type":"maintenance"`) {
			told.Add(1)
			if c.brake.Maintenance(c.lifetime) != nil {
				held.Add(1)
			}
		}
	}}
	callCode(c, "workspaces.list", "{}")
	if told.Load() == 0 || held.Load() != told.Load() {
		t.Fatalf("told %d times, held %d of them", told.Load(), held.Load())
	}
}

// A renewal of the sign-in refused for maintenance says nothing about the sign-in: it stays.
func TestMaintenanceNeverSignsOut(t *testing.T) {
	c, p := issuerCore(t, func(w http.ResponseWriter, _ *http.Request) { refuseForMaintenance(w) }, time.Now().Add(-time.Minute))
	server, err := url.Parse(c.issuer)
	if err != nil {
		t.Fatal(err)
	}
	c.http = &http.Client{Transport: c.serverTransport(http.DefaultTransport, server.Host)}
	if code := callCode(c, "workspaces.list", "{}"); code != "maintenance" {
		t.Fatalf("workspaces.list = %q", code)
	}
	c.mu.Lock()
	signedIn := c.session != nil
	c.mu.Unlock()
	if _, err := c.store.Load(c.issuer); !signedIn || err != nil {
		t.Fatalf("session %v, saved sign-in %v", signedIn, err)
	}
	for len(p.events) > 0 {
		if event := <-p.events; event["type"] == "session" {
			t.Fatalf("event = %v", event)
		}
	}
}
