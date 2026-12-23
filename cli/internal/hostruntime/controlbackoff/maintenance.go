package controlbackoff

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// askAgain is how soon after an answer a person's request may ask the server again.
	askAgain = 5 * time.Second
	// maintenanceWait holds when the answer named no time, or when the server gave none at all (it is being updated).
	maintenanceWait    = time.Minute
	maximumWait        = 5 * time.Minute
	maintenanceTimeout = 10 * time.Second
	maximumAnswer      = 64 << 10
	// maintenanceProbe needs no sign-in. Only its 200 says that maintenance is over: another answer may come from a proxy.
	maintenanceProbe = "/v1/client-configuration"
)

// maintenanceHold is the server's maintenance answer, repeated to every request of this computer until its Retry-After has
// passed. Then one request of the transport's own asks whether it is over; until it is, no other goes out.
type maintenanceHold struct {
	answer []byte // the body as the server sent it; nil while maintenance is not on
	server url.URL
	at     time.Time
	until  time.Time
	asking chan struct{} // closed when the running question is answered
}

// Maintenance is the refusal of a server in maintenance, nil while it is not. It is for what a person asks now: when the
// last answer said maintenance, it asks the server again instead of waiting for the next turn.
func (t *Transport) Maintenance(ctx context.Context) error {
	t.mu.Lock()
	if t.hold.answer == nil {
		t.mu.Unlock()
		return nil
	}
	if t.now().Sub(t.hold.at) >= askAgain {
		asked := t.askLocked()
		t.mu.Unlock()
		select {
		case <-asked:
		case <-ctx.Done():
			return ctx.Err()
		}
		t.mu.Lock()
	}
	answer := t.hold.answer
	t.mu.Unlock()
	if answer == nil {
		return nil
	}
	return refusal(answer)
}

func refusal(answer []byte) error {
	var body struct {
		Error struct {
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(answer, &body)
	return api.MaintenanceRefusal(http.StatusServiceUnavailable, maintenance.Code, body.Error.Details)
}

// heldForMaintenance answers request from memory while maintenance holds, nil when it may go out. Update files are served
// during maintenance and are not held.
func (t *Transport) heldForMaintenance(request *http.Request) *http.Response {
	if t.Host == "" || request.URL.Host != t.Host || !strings.HasPrefix(request.URL.Path, "/v1/") {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hold.answer != nil && !t.now().Before(t.hold.until) {
		asked := t.askLocked()
		t.mu.Unlock()
		select {
		case <-asked:
		case <-request.Context().Done():
		}
		t.mu.Lock()
	}
	if t.hold.answer == nil {
		return nil
	}
	if request.Body != nil {
		_ = request.Body.Close()
	}
	wait := max(1, int(t.hold.until.Sub(t.now()).Seconds()))
	return &http.Response{
		Status: "503 Service Unavailable", StatusCode: http.StatusServiceUnavailable, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {"application/json"}, "Retry-After": {strconv.Itoa(wait)}},
		Body:          io.NopCloser(bytes.NewReader(t.hold.answer)),
		ContentLength: int64(len(t.hold.answer)),
		Request:       request,
	}
}

// askLocked starts the one question, or joins the one under way. It does not end with the caller who started it.
func (t *Transport) askLocked() <-chan struct{} {
	if t.hold.asking != nil {
		return t.hold.asking
	}
	asked, server := make(chan struct{}), t.hold.server
	t.hold.asking = asked
	go func() {
		defer safego.Report()
		on := t.ask(server)
		t.mu.Lock()
		defer t.mu.Unlock()
		switch {
		case !on:
			t.hold = maintenanceHold{}
		case !t.now().Before(t.hold.until): // no answer: the server is down while maintenance is on
			t.hold.until = t.now().Add(time.Duration(float64(maintenanceWait) * t.jitter()))
			fallthrough
		default:
			t.hold.at, t.hold.asking = t.now(), nil
		}
		close(asked)
	}()
	return asked
}

// ask reports whether maintenance is still on; a server that does not answer has not said that it is over.
func (t *Transport) ask(server url.URL) bool {
	ctx, cancel := context.WithTimeout(context.Background(), maintenanceTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, (&url.URL{Scheme: server.Scheme, Host: server.Host, Path: maintenanceProbe}).String(), nil)
	if err != nil {
		return true
	}
	response, err := t.Base.RoundTrip(request)
	if err != nil {
		return true
	}
	defer response.Body.Close()
	return t.noteMaintenance(&server, response) || response.StatusCode != http.StatusOK
}

// noteMaintenance starts or prolongs the hold when response is the maintenance answer. The body stays readable.
func (t *Transport) noteMaintenance(server *url.URL, response *http.Response) bool {
	if response.StatusCode != http.StatusServiceUnavailable || response.Body == nil {
		return false
	}
	answer, err := io.ReadAll(io.LimitReader(response.Body, maximumAnswer))
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(answer), response.Body), response.Body}
	if err != nil {
		return false
	}
	if _, on := maintenance.FromResponse(response.StatusCode, answer); !on {
		return false
	}
	wait := maintenanceWait
	if seconds, err := strconv.Atoi(response.Header.Get("Retry-After")); err == nil && seconds > 0 {
		wait = min(time.Duration(seconds)*time.Second, maximumWait)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.hold.answer, t.hold.server, t.hold.at, t.hold.until = answer, *server, t.now(), t.now().Add(wait)
	return true
}
