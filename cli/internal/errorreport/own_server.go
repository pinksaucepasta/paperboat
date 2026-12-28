package errorreport

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/clientreport"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/serverfeature"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// Reports with a server that is not Paperboat's own go to that server (POST clientreport.Path), signed in as this
// person or machine, and never to us. Only error events do: no logs, metrics or traces.

// ServerAccess is how reports reach the person's own server.
type ServerAccess struct {
	// Sign adds this sign-in's credentials for server to a request with body; an error drops the report.
	Sign func(ctx context.Context, server string, request *http.Request, body []byte) error
	// Transport carries the requests; nil is the process's own.
	Transport http.RoundTripper
}

var serverAccess atomic.Pointer[ServerAccess]

// UseServerAccess installs it for the process; without one no report goes to a server.
func UseServerAccess(access ServerAccess) { serverAccess.Store(&access) }

// appServer is the server the phone app reports to: nil in pb, which finds it itself (reportServer); "" is Paperboat's.
var appServer atomic.Pointer[string]

// UseServer names the server an app's reports go to ("" for Paperboat's own). Call ApplyChoice after it.
func UseServer(server string) { appServer.Store(&server) }

// router gives each event to one place, chosen when it is captured: our tracker, or the person's own server.
type router struct {
	sentry.Transport
	server *atomic.Pointer[string]
	own    *ownServer
}

func (r router) SendEvent(event *sentry.Event) {
	if server := r.server.Load(); server != nil && *server != "" {
		r.own.queueEvent(*server, event)
		return
	}
	r.Transport.SendEvent(event)
}

func (r router) FlushWithContext(ctx context.Context) bool {
	return r.own.wait(ctx) && r.Transport.FlushWithContext(ctx)
}

func (r router) Flush(timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return r.FlushWithContext(ctx)
}

const (
	// After a report that did not arrive, the next ones are dropped for this long, doubling up to the maximum. A
	// report is never sent twice: a server that is down or fails is not loaded by reports about it.
	ownServerPause    = time.Minute
	ownServerMaxPause = time.Hour
)

type ownReport struct {
	server string
	body   []byte
}

// ownServer sends reports one after the other in the background.
type ownServer struct {
	off     *atomic.Bool
	mu      sync.Mutex
	waiting []ownReport
	sending bool
	idle    chan struct{} // closed when sending ends
	paused  time.Time
	pause   time.Duration
	offers  string // the server that last said it takes reports; only run uses it
}

func (o *ownServer) queueEvent(server string, event *sentry.Event) {
	report, ok := serverReport(event)
	if !ok {
		return
	}
	body, err := json.Marshal(report)
	if err != nil || len(body) > clientreport.MaxBytes {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.waiting) >= queueCapacity || time.Now().Before(o.paused) {
		return
	}
	o.waiting = append(o.waiting, ownReport{server, body})
	if !o.sending {
		o.sending, o.idle = true, make(chan struct{})
		go o.run()
	}
}

func (o *ownServer) run() {
	for {
		o.mu.Lock()
		if len(o.waiting) == 0 {
			o.sending = false
			close(o.idle)
			o.mu.Unlock()
			return
		}
		next := o.waiting[0]
		o.waiting = o.waiting[1:]
		o.mu.Unlock()
		if o.off.Load() { // turned off while it waited
			continue
		}
		err := o.send(next)
		o.mu.Lock()
		if err == nil {
			o.pause = 0
		} else {
			o.pause = min(max(2*o.pause, ownServerPause), ownServerMaxPause)
			o.paused, o.waiting = time.Now().Add(o.pause), nil
		}
		o.mu.Unlock()
	}
}

func (o *ownServer) wait(ctx context.Context) bool {
	o.mu.Lock()
	idle, sending := o.idle, o.sending
	o.mu.Unlock()
	if !sending {
		return true
	}
	select {
	case <-idle:
		return true
	case <-ctx.Done():
		return false
	}
}

// send posts one report. Its client is a plain one: the API client reports its own failed requests, and a report about
// a report would never end.
func (o *ownServer) send(report ownReport) error {
	access := serverAccess.Load()
	if access == nil {
		return errors.New("no sign-in to report with")
	}
	transport := access.Transport
	if transport == nil {
		transport = ownServerTransport
	}
	client := &http.Client{Transport: transport, Timeout: flushLimit, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if o.offers != report.server {
		if err := takesReports(client, report.server); err != nil {
			return err
		}
		o.offers = report.server
	}
	ctx := context.Background()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, report.server+clientreport.Path, bytes.NewReader(report.body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "paperboat/"+buildinfo.Version)
	if err := access.Sign(ctx, report.server, request, report.body); err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	_ = response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return errors.New("the server did not take the report: " + strconv.Itoa(response.StatusCode))
	}
	return nil
}

var ownServerTransport http.RoundTripper = &http.Transport{Proxy: httptransport.ProxyFunc(httptransport.DefaultProxySource()), ForceAttemptHTTP2: true, IdleConnTimeout: 30 * time.Second}

// takesReports asks the server, without a sign-in, whether reports are among its features.
func takesReports(client *http.Client, server string) error {
	response, err := client.Get(server + "/v1/client-configuration")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	var answer struct {
		Data struct {
			Features []string `json:"features"`
		} `json:"data"`
	}
	if response.StatusCode != http.StatusOK {
		return errors.New("the server's configuration could not be read: " + strconv.Itoa(response.StatusCode))
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 256<<10)).Decode(&answer); err != nil {
		return err
	}
	if !slices.Contains(answer.Data.Features, serverfeature.ClientReports) {
		return errors.New("the server does not take reports")
	}
	return nil
}

// serverReport is an error event, already past sanitize, as the server takes it: fixed words only, so without
// the error's text. Other signals, and the event that ends a failure streak, are not sent.
func serverReport(event *sentry.Event) (clientreport.Report, bool) {
	if event == nil || event.Type != "" || len(event.Exception) != 1 || event.Level == sentry.LevelInfo {
		return clientreport.Report{}, false
	}
	tags := event.Tags
	r := clientreport.Report{
		SupportReference: cmp.Or(tags["support_reference"], supportref.New()), Component: tags["component"], Release: event.Release,
		Operation: clientreport.Operation(tags["operation"]), Stage: clientreport.Stage(tags["stage"]),
		Code:  clientreport.Code(cmp.Or(tags["code"], event.Exception[0].Type)), // Capture sends its classification as the type only
		Cause: cmp.Or(tags["cause"], "internal"), ErrorType: cmp.Or(tags["error_type"], "error"),
		SourceFile: tags["source_file"], SourceFunction: tags["source_function"],
	}
	r.SourceLine, _ = strconv.Atoi(tags["source_line"])
	r.Errno, _ = strconv.Atoi(tags["errno"])
	r.HTTPStatus, _ = strconv.Atoi(tags["http_status"])
	if r.Errno > 65535 { // a Windows status, which the server has no room for
		r.Errno = 0
	}
	if chain := tags["error_chain"]; chain != "" {
		r.ErrorChain = strings.Split(chain, ",")
	}
	if stack := event.Exception[0].Stacktrace; stack != nil && (r.SourceFile == "" || r.Code == "process_panic") {
		if frame := failedFrame(stack.Frames, r.Code == "process_panic"); frame.Filename != "" {
			r.SourceFile, r.SourceFunction, r.SourceLine = reporting.SafeSourceFile(frame.Filename), reporting.SafeSourceFunction(frame.Function), frame.Lineno
		}
	}
	return r, r.Valid()
}

// failedFrame is where a failure happened. A live stack (safeStack) has its innermost call first, and a panic's own
// function after runtime.gopanic; the stack of an earlier crash (CrashFrames) has it last.
func failedFrame(frames []sentry.Frame, crashed bool) sentry.Frame {
	if crashed {
		if i := slices.IndexFunc(frames, func(f sentry.Frame) bool { return f.Function == "runtime.gopanic" }); i >= 0 {
			frames = frames[i:]
		} else {
			frames = slices.Clone(frames)
			slices.Reverse(frames)
		}
	}
	for _, frame := range frames {
		if frame.Filename != "" && frame.Function != "panic" && !strings.HasPrefix(frame.Function, "runtime.") {
			return frame
		}
	}
	return sentry.Frame{}
}

// CaptureApp reports an error the app's own code (not the core) met: its type and where it was thrown, under the
// support reference the person was shown, if any.
func (r *Reporter) CaptureApp(ctx context.Context, reference, errorType, file, function string, line int) {
	if supportref.Valid(reference) {
		ctx = supportref.WithContext(ctx, reference)
	}
	ctx = r.ambient(ctx)
	f := ProjectFault(ctx, clientreport.App, "command", "process", "unexpected_failure", errors.New("app error"))
	f.ErrorMessage = ""
	if errorType = strings.TrimLeft(errorType, "_"); reporting.ValidErrorType(errorType) {
		f.ErrorType, f.ErrorChain = errorType, []string{errorType}
	}
	f.SourceFile, f.SourceFunction, f.SourceLine = reporting.SafeSourceFile(file), reporting.SafeSourceFunction(function), min(max(line, 0), 1_000_000)
	r.captureFault(ctx, f, true, true)
}
