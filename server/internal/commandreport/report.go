// Package commandreport sends the failures of a server command (enroll-node), which runs without the server's own reporting
// and its database, to the error tracker.
package commandreport

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

var ErrConfig = errors.New("invalid error reporting configuration")
var label = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)

const commandFaultMarker = "paperboat.command_fault.v1"

type Config struct {
	Enabled                   bool
	DSN, Release, Environment string
	Logger                    *slog.Logger
}

type Reporter struct {
	client        *sentry.Client
	logger        *slog.Logger
	mu            sync.Mutex
	deliveryClass string // of the failure that was logged last; "" while events arrive
	logLimit      *reporting.FloodGuard
}

type deliveryTransport struct {
	reporter *Reporter
	base     http.RoundTripper
}

func (t deliveryTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(request)
	if err != nil {
		t.reporter.delivery(err)
	} else if response.StatusCode >= http.StatusBadRequest {
		t.reporter.delivery(supportreport.WithDiagnosticStatus(response.StatusCode, nil))
	} else {
		t.reporter.delivery(nil)
	}
	return response, err
}

func New(c Config) (*Reporter, error) {
	r := &Reporter{logger: c.Logger, logLimit: reporting.NewFloodGuard("")}
	if r.logger == nil {
		r.logger = slog.Default()
	}
	if !c.Enabled {
		return r, nil
	}
	if c.DSN == "" || !label.MatchString(c.Release) || !label.MatchString(c.Environment) {
		return nil, ErrConfig
	}
	transport := sentry.NewHTTPTransport()
	// Room for the failure events beside a full burst of log events.
	transport.BufferSize, transport.Timeout = 4+reporting.LogEventBurst, 2*time.Second
	//paperboat:allow-source-policy default-http owner=commandreport reason=sdk_http_client_timeout_2s
	client, err := sentry.NewClient(sentry.ClientOptions{Dsn: c.DSN, Release: c.Release, Environment: c.Environment, Transport: transport, HTTPTransport: deliveryTransport{reporter: r, base: http.DefaultTransport}, MaxBreadcrumbs: -1,
		Integrations: func([]sentry.Integration) []sentry.Integration { return nil },
		BeforeSend:   cleanEvent,
	})
	if err != nil {
		return nil, ErrConfig
	}
	r.client = client
	return r, nil
}

// FromEnv is disabled, never an error, when reporting is off or not configured: reporting must not stop a command.
func FromEnv() *Reporter {
	r, err := New(Config{Enabled: os.Getenv("PAPERBOAT_SENTRY_ENABLED") == "true", DSN: os.Getenv("PAPERBOAT_SENTRY_DSN"), Release: os.Getenv("PAPERBOAT_SENTRY_RELEASE"), Environment: os.Getenv("PAPERBOAT_SENTRY_ENVIRONMENT")})
	if err != nil {
		return &Reporter{logger: slog.Default()}
	}
	return r
}

// LogReporting implements reporting.LogSink.
func (r *Reporter) LogReporting() bool { return r.client != nil }

// CaptureLog implements reporting.LogSink: one error event of a log record, limited as the server's are.
func (r *Reporter) CaptureLog(entry reporting.LogEvent) {
	if !r.LogReporting() {
		return
	}
	if admitted, suppressed := r.logLimit.AdmitLog(reporting.LogSource(entry), entry.Suppressed); admitted {
		if event := supportreport.NewLogEvent(entry, suppressed); event != nil {
			r.client.CaptureEvent(event, nil, nil)
		}
	}
}

// Capture is one failure of a command's own work (operation, stage and code as the server names them): local
// evidence always, and one event with its stack when reporting is on. A failure that can repeat is gated by the
// caller's reporting.Streaks, so a streak is one event.
func (r *Reporter) Capture(operation, stage, code string, err error) {
	if err == nil {
		return
	}
	ctx := supportreport.WithFailureIdentity(context.Background(), "", "", supportreport.NewReference())
	stack := sentry.NewStacktrace()
	fault := supportreport.ProjectFaultWithStack(ctx, "paperboat-server", operation, stage, code, err, stack)
	logContext := context.Background()
	if r.client != nil && fault.Severity == "error" && fault.Outcome == "failed" {
		if event := supportreport.NewFaultEvent(fault, stack); event != nil {
			event.Tags[commandFaultMarker] = "true"
			logContext = reporting.MarkReported(logContext) // the event is sent here; its log record must not send another
			r.client.CaptureEvent(event, nil, nil)
		}
	}
	r.logger.Log(logContext, faultLevel(fault), "command failed", fault.LogAttrs()...)
}

// ReportGoroutinePanics makes r the process's goroutine panic reporter (shared/safego): one event with the panic's
// stack under operation, sent before the process still crashes. The process's main calls safego.Hold.
func (r *Reporter) ReportGoroutinePanics(operation string) {
	safego.SetReporter(func() { r.Capture(operation, "worker_exit", "panic", supportreport.ErrPanic) }, func(context.Context) { r.Close() })
}

// Close sends what was captured, for at most two seconds.
func (r *Reporter) Close() {
	if r.client == nil {
		return
	}
	if !r.client.Flush(2 * time.Second) {
		r.delivery(context.DeadlineExceeded)
	}
	r.client.Close()
}

// delivery logs that events do not arrive, once per kind of failure. Never an event: that would be about the delivery that just failed.
func (r *Reporter) delivery(err error) {
	if err == nil {
		r.mu.Lock()
		r.deliveryClass = ""
		r.mu.Unlock()
		return
	}
	fault := supportreport.ProjectFault(context.Background(), "paperboat-server", "service_lifecycle", "service_error", "sentry_delivery_failed", err)
	class := strings.Join([]string{fault.Cause, fault.ErrorType, strconv.Itoa(fault.Errno), strconv.Itoa(fault.HTTPStatus)}, "\x00")
	r.mu.Lock()
	changed := class != r.deliveryClass
	r.deliveryClass = class
	r.mu.Unlock()
	if changed {
		r.logger.Log(reporting.MarkReported(context.Background()), faultLevel(fault), "error reports are not delivered", fault.LogAttrs()...)
	}
}

// cleanEvent admits only the sanitized error-log and command-failure events.
func cleanEvent(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
	if event == nil || event.Tags["code"] != "error_log" && event.Tags[commandFaultMarker] != "true" {
		return nil
	}
	return supportreport.SanitizeFaultEvent(event)
}

func faultLevel(fault supportreport.Fault) slog.Level {
	switch fault.Severity {
	case "info":
		return slog.LevelInfo
	case "warning":
		return slog.LevelWarn
	default:
		return slog.LevelError
	}
}
