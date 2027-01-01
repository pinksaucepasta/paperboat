//go:build linux

package appcore

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/controlbackoff"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// Maintenance is a state of the app, not a failure: every request stays quiet until the server's Retry-After has passed
// (controlbackoff, as pb), the app is told once (a maintenance event), and nothing is signed out or removed.

const maintenanceSentence = "Paperboat is under maintenance."

// serverTransport is base behind pb's maintenance brake. What the app is told is read from what the brake returns, so that
// it holds already when the app hears of it.
func (c *Core) serverTransport(base http.RoundTripper, host string) http.RoundTripper {
	c.brake = &controlbackoff.Transport{Base: base, Host: host}
	return maintenanceWatch{c, c.brake, host}
}

type maintenanceWatch struct {
	c     *Core
	brake http.RoundTripper
	host  string
}

func (w maintenanceWatch) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := w.brake.RoundTrip(request)
	// Only the API says: release files and the like are served during maintenance too.
	if err != nil || request.URL.Host != w.host || !strings.HasPrefix(request.URL.Path, "/v1/") || response.Body == nil {
		return response, err // a silent server has not said that it is over
	}
	if response.StatusCode == http.StatusServiceUnavailable {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		response.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), response.Body), response.Body}
		if notice, on := maintenance.FromResponse(response.StatusCode, body); on {
			seconds, _ := strconv.Atoi(response.Header.Get("Retry-After"))
			w.c.maintenanceOn(notice, time.Duration(seconds)*time.Second)
			return response, nil
		}
	}
	// Whether it is over is the brake's to say, never an answer's status.
	w.c.askMaintenance(request.Context())
	return response, nil
}

// maintenanceState is what the server last said while it is in maintenance.
type maintenanceState struct {
	notice maintenance.Notice
	wait   time.Duration
}

func (c *Core) maintenanceOn(notice maintenance.Notice, wait time.Duration) {
	if wait <= 0 {
		wait = time.Minute
	}
	c.mu.Lock()
	c.maintenance = &maintenanceState{notice, min(wait, 5*time.Minute)}
	ask := !c.maintenanceAsking
	c.maintenanceAsking = true
	c.mu.Unlock()
	c.emitMaintenance()
	if ask {
		go c.askUntilOver()
	}
}

func (c *Core) maintenanceOver() {
	c.mu.Lock()
	was := c.maintenance != nil
	c.maintenance = nil
	c.mu.Unlock()
	if !was {
		return
	}
	c.emit("maintenance", map[string]any{"on": false})
	// What the lists asked meanwhile was refused: they read again.
	c.emit("data.changed", map[string]any{"kinds": []string{"files", "machines", "terminals", "tunnels"}})
}

// emitMaintenance tells the app what holds now. The end and the text go as they came: the app words the time, in the
// phone's zone, which Go does not know on Android.
func (c *Core) emitMaintenance() {
	c.mu.Lock()
	state := c.maintenance
	c.mu.Unlock()
	if state == nil {
		return
	}
	fields := map[string]any{"on": true, "text": state.notice.Text}
	if end := state.notice.ExpectedEnd; end != nil {
		fields["expectedEnd"] = end.UTC().Format(time.RFC3339)
	}
	c.emit("maintenance", fields)
}

// askUntilOver is the one asker: after each wait it asks whether maintenance is over, not while the app is away.
func (c *Core) askUntilOver() {
	defer safego.Report()
	for {
		c.mu.Lock()
		state := c.maintenance
		c.maintenanceAsking = state != nil
		c.mu.Unlock()
		if state == nil {
			return
		}
		select {
		case <-c.lifetime.Done():
			return
		case <-time.After(state.wait):
		}
		if !c.background.Load() {
			c.askMaintenance(c.lifetime)
		}
	}
}

// askMaintenance asks the server now whether it is over (the brake joins a question under way).
func (c *Core) askMaintenance(ctx context.Context) {
	c.mu.Lock()
	on := c.maintenance != nil
	c.mu.Unlock()
	if on && c.brake.Maintenance(ctx) == nil {
		c.maintenanceOver()
	}
}
