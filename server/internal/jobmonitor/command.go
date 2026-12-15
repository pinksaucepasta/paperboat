package jobmonitor

import (
	"context"
	"log/slog"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const commandFaultMarker = "paperboat.command_fault.v1"

// Capture is one failure of a command's own work (operation, stage and code as the server names them): local
// evidence always, and one event with its stack when reporting is on. A failure that can repeat is gated by the
// caller's reporting.Streaks, so a streak is one event.
func (m *Monitor) Capture(operation, stage, code string, err error) supportreport.Fault {
	if err == nil {
		return supportreport.Fault{}
	}
	ctx := supportreport.WithFailureIdentity(context.Background(), "", "", supportreport.NewReference())
	stack := sentry.NewStacktrace()
	fault := supportreport.ProjectFaultWithStack(ctx, "paperboat-server", operation, stage, code, err, stack)
	logContext := context.Background()
	if m != nil && m.client != nil && fault.Severity == "error" && fault.Outcome == "failed" {
		if event := supportreport.NewFaultEvent(fault, stack); event != nil {
			event.Tags[commandFaultMarker] = "true"
			logContext = reporting.MarkReported(logContext) // the event is sent here; its log record must not send another
			if m.client.CaptureEvent(event, nil, nil) == nil {
				m.submissionsDropped.Add(1)
			}
		}
	}
	logger := slog.Default()
	if m != nil && m.logger != nil {
		logger = m.logger
	}
	logger.Log(logContext, faultLevel(fault), "command failed", fault.LogAttrs()...)
	return fault
}

// ReportGoroutinePanics makes m the process's goroutine panic reporter (shared/safego): one event with the panic's
// stack under operation, sent before the process still crashes. The process's main calls safego.Hold.
func (m *Monitor) ReportGoroutinePanics(operation string) {
	safego.SetReporter(func() { m.Capture(operation, "worker_exit", "panic", supportreport.ErrPanic) }, func(context.Context) { m.Close() })
}
