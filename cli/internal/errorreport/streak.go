package errorreport

import (
	"context"
	"path/filepath"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// Streak reports one retry loop's failures through one reporting.Streaks key, which owns the streak's state: the
// first failure of each kind (stage, code, cause) goes through CaptureFailure, so an unexpected one is an exception
// with its stack and failing step; repeats are not reported again however long the loop retries; at most 16 kinds
// are recorded (then one overflow record) and 4 raised per streak; the first success after a reported failure sends
// one recovery event, grouped with that failure. An answer the server gave (HTTP 5xx or 429) is recorded but is no
// exception here: the server reports its own, and an outage must not send one event per machine.
//
// The zero value with its labels set is ready and safe for concurrent use. An empty Component is the process's own.
type Streak struct {
	Component, Operation, Code string

	streaks reporting.Streaks
}

// Fail records one failed attempt at stage.
func (s *Streak) Fail(ctx context.Context, stage string, err error) {
	if err == nil || diagnosticlog.QuietFailure(err) {
		return
	}
	r := Current()
	ctx = r.ambient(ctx)
	f := ProjectFault(ctx, s.component(r), s.Operation, stage, s.Code, err)
	if f.Code == "" || f.Outcome == "canceled" {
		return
	}
	failure := s.streaks.Fail("", f.Stage+"/"+f.Code+"/"+f.Cause, false, exceptionWorthy(f, false) && !serverAnswer(f))
	if !failure.Record {
		return
	}
	f, sent := r.captureFault(ctx, f, failure.Raise, false)
	failure.Keep(f, sent)
}

// Succeed ends a failure streak; it reports the recovery once.
func (s *Streak) Succeed(ctx context.Context) {
	end := s.streaks.Recover("")
	if first, ok := end.First.(Fault); ok {
		Current().captureRecovery(ctx, first, end.Sent)
	}
}

func (s *Streak) component(r *Reporter) string {
	if s.Component != "" {
		return s.Component
	}
	if r != nil {
		if value := r.component.Load(); value != nil {
			return *value
		}
	}
	return "paperboat-cli"
}

// serverAnswer is a failure the server answered (5xx, 429): the server owns its report.
func serverAnswer(f Fault) bool { return f.HTTPStatus == 429 || f.HTTPStatus >= 500 }

// captureRecovery records the end of the streak that began with f, and sends it as an info event grouped with f's
// issue when f was sent as an exception.
func (r *Reporter) captureRecovery(ctx context.Context, f Fault, event bool) {
	f.Outcome, f.Severity = "success", "info"
	if pc, file, line, ok := runtime.Caller(2); ok {
		f.SourceFile, f.SourceLine = filepath.Base(file), line
		if function := runtime.FuncForPC(pc); function != nil {
			f.SourceFunction = reporting.SafeSourceFunction(function.Name())
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = supportref.WithContext(ctx, f.SupportReference)
	if observer := localFaultObserver.Load(); observer != nil {
		copy := f
		copy.ErrorChain = append([]string(nil), f.ErrorChain...)
		observer.observe(ctx, copy)
	}
	if !event || !r.beginSubmit(false) {
		return
	}
	defer r.fence.End()
	admitted, suppressed := r.flood.Admit(f.Component + "/" + f.Stage + "/" + f.Code + "/" + f.Cause + "/recovered")
	if !admitted || !r.admit(time.Now()) {
		return
	}
	r.client.CaptureEvent(r.faultEvent(r.context(ctx), f, suppressed, 3), nil, nil)
}
