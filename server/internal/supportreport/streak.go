package supportreport

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// CaptureStreak reports a failure that repeats until it recovers (a loop's retries, a dependency every request needs)
// once per streak of key (reporting.Streaks): it captures the streak's first failure (CaptureFromContext) and reports
// whether it did; the caller logs the others as before. A canceled request is no failure and does not count.
func CaptureStreak(ctx context.Context, streaks *reporting.Streaks, key, operation, stage, code string, err error) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	failure := streaks.Fail(key, "", false, true)
	if !failure.Raise {
		return false
	}
	sc, _ := ctx.Value(signalContextKey{}).(signalContext)
	if sc.service == nil {
		// Without a bound reporter the failure becomes an event through the log bridge, if at all: whether it was
		// sent is unknown here, so its recovery stays a log record.
		CaptureFromContext(ctx, "paperboat-server", operation, stage, code, err)
		return true
	}
	stack := sentry.NewStacktrace()
	fault := sc.service.CaptureFailureWithStack(ctx, "paperboat-server", operation, stage, code, err, stack)
	sc.service.logFaultFrom(1, ctx, faultLogLevel(fault), "operation failed", fault)
	if fault.sent != nil && sc.service.client != nil {
		failure.Keep(sentFailure{service: sc.service, fault: fault, stack: stack}, true)
	}
	return true
}

// EndStreak ends key's streak with one info record of how many failures it held and for how long, and, when the
// streak's failure was sent as an event, one info event grouped with it; it returns the count (0 when key was not
// failing). It costs one atomic load when nothing is failing.
func EndStreak(ctx context.Context, streaks *reporting.Streaks, key, operation string) uint64 {
	end := streaks.Recover(key)
	if end.Failures > 0 {
		slog.InfoContext(ctx, "failure streak ended", "component", "paperboat-server", "operation", operation, "streak_failures", end.Failures, "streak_seconds", int64(time.Since(end.Since)/time.Second))
		if failure, ok := end.First.(sentFailure); ok && end.Sent {
			failure.service.captureRecovery(failure.fault, failure.stack)
		}
	}
	return end.Failures
}

// sentFailure is a streak's failure as it was queued for its event, kept for the streak's recovery.
type sentFailure struct {
	service *Service
	fault   Fault
	stack   *sentry.Stacktrace
}

// captureRecovery sends the end of a streak as its failure's event again at info level with outcome success: the same
// exception, stack and fingerprint, so it lands in the failure's issue. Nothing is sent unless the worker sent that
// failure's event (dropped, or still queued). It has its own flood key, so it never uses the failure's, and stores no
// support record: the streak's end is logged.
func (s *Service) captureRecovery(fault Fault, stack *sentry.Stacktrace) {
	if fault.sent == nil || !fault.sent.Load() || !s.beginAdmission() {
		return
	}
	defer s.endAdmission()
	if s.client == nil {
		return
	}
	fault.Outcome, fault.Severity = "success", "info"
	event := NewFaultEvent(fault, cleanStack(stack))
	if event == nil {
		s.sdkSubmissionsDropped.Add(1)
		return
	}
	if ok, _ := s.flood.Admit(fault.Component + "/" + fault.Operation + "/" + fault.Stage + "/" + fault.Code + "/" + fault.Cause + "/" + fault.Dispatch[routeTemplateTag] + "/recovered"); !ok {
		s.sdkSubmissionsDropped.Add(1)
		return
	}
	event.EventID, event.Timestamp, event.Release = sentry.EventID(strings.ReplaceAll(uuid.NewString(), "-", "")), time.Now().UTC(), s.release
	if s.client.CaptureEvent(event, nil, nil) == nil {
		s.sdkSubmissionsDropped.Add(1)
	}
}
