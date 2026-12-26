package errorreport

import (
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// samplerInterval is how often the sampler ticks; each tick also re-reads the telemetry choice.
var samplerInterval = 30 * time.Second

var errTelemetryOff = errors.New("telemetry is off")

// ApplyChoice re-reads the reporting choice (environment, then pb config set telemetry) and applies it to the
// running reporter: off stops every submission and drops what the SDK still has queued; on resumes. It never
// enables what the build or environment disables, because ReportingChoice owns that rule (Tailscale's runtime gate:
// logtail.SetEnabled). Local diagnostics are not affected: they run before the reporter is asked.
func (r *Reporter) ApplyChoice() {
	if r == nil || r.client == nil {
		return
	}
	r.choiceMu.Lock()
	defer r.choiceMu.Unlock()
	on, _, server := reportingChoice(r.buildDSN)
	// An unreadable config hides what the person chose: it never turns reports back on.
	if _, err := config.Load(command.Load().config); err != nil && on {
		return
	}
	if old := r.server.Load(); old != nil && *old != server {
		r.disabled.Store(true) // nothing is captured for one server and sent to another
	}
	r.server.Store(&server)
	r.disabled.Store(!on)
}

// offGate refuses every request to our tracker while telemetry is off or reports go to the person's own server, so
// signals the SDK queued before that changed are dropped instead of sent.
type offGate struct {
	next   http.RoundTripper
	off    *atomic.Bool
	server *atomic.Pointer[string]
}

func (g offGate) closed() bool {
	server := g.server.Load()
	return g.off.Load() || server != nil && *server != ""
}

func (g offGate) RoundTrip(req *http.Request) (*http.Response, error) {
	if g.closed() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errTelemetryOff
	}
	return g.next.RoundTrip(req)
}
