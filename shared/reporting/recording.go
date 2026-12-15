package reporting

import (
	"context"
	"sync"
	"time"

	"github.com/getsentry/sentry-go"
)

// NewRecordingReporter is an enabled reporter with the production filters and limits that sends nothing: events
// returns the exception events it would have sent (not a streak's info-level recovery), and local, when set, receives each local fault. It is for tests
// in other modules, which count what reaches the tracker.
func NewRecordingReporter(component string, local func(Fault)) (reporter *Reporter, events func() []*sentry.Event, err error) {
	recorder := &eventRecorder{}
	client, err := sentry.NewClient(options(component, "release", "https://public@example.invalid/1", recorder))
	if err != nil {
		return nil, nil, err
	}
	if local == nil {
		local = func(Fault) {}
	}
	reporter = &Reporter{client: client, hub: sentry.NewHub(client, sentry.NewScope()), enabled: true, component: component, flood: NewFloodGuard(""), localFault: local}
	return reporter, recorder.exceptions, nil
}

type eventRecorder struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (*eventRecorder) Configure(sentry.ClientOptions) {}
func (r *eventRecorder) SendEvent(event *sentry.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}
func (*eventRecorder) Flush(time.Duration) bool              { return true }
func (*eventRecorder) FlushWithContext(context.Context) bool { return true }
func (*eventRecorder) Close()                                {}

func (r *eventRecorder) exceptions() []*sentry.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*sentry.Event
	for _, event := range r.events {
		if len(event.Exception) > 0 && event.Level != sentry.LevelInfo {
			out = append(out, event)
		}
	}
	return out
}
