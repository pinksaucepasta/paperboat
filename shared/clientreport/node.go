package clientreport

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// The programs of a node. They report to the server they are connected to, with the node's own credential.
const (
	Relay = "paperboat-relay"
	Edge  = "paperboat-edge"
	// NodePath is the server's intake for them.
	NodePath = "/v1/nodes/error-reports"
	// NodeLinesPath is the server's intake for their log lines.
	NodeLinesPath = "/v1/nodes/log-lines"
	// MaxNodeLines is how many lines one request holds, and MaxNodeLinesBytes how long it may be.
	MaxNodeLines, MaxNodeLinesBytes = 100, 128 << 10
	// MaxAge is how old a failure may be when its report arrives.
	MaxAge = 7 * 24 * time.Hour
)

// NodeReport is a Report of a relay or an edge. It says how long ago the failure was, since it waits while the server is away.
type NodeReport struct {
	Report
	AgeSeconds int64 `json:"age_seconds,omitempty"`
}

// NodeLines are log lines of a relay or an edge, in the order they were written.
type NodeLines struct {
	Lines []reporting.Line `json:"lines"`
}

// ValidNode is whether every field holds only what a relay's or an edge's own reports can hold.
func (r Report) ValidNode() bool {
	return (r.Component == Relay || r.Component == Edge) && reporting.ValidService(r.Operation, r.Stage, r.Code, r.Cause) && r.validFields()
}

// FromEvent reads the fixed words of an error event that is past its program's filter; the error's text stays behind.
func FromEvent(event *sentry.Event) Report {
	tags := event.Tags
	r := Report{
		SupportReference: tags["support_reference"], Component: tags["component"], Release: event.Release,
		Operation: tags["operation"], Stage: tags["stage"], Code: tags["code"], Cause: tags["cause"], ErrorType: tags["error_type"],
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
	if len(event.Exception) == 0 {
		return r
	}
	r.Code = cmp.Or(r.Code, event.Exception[0].Type)
	if stack := event.Exception[0].Stacktrace; stack != nil && (r.SourceFile == "" || r.Code == "process_panic") {
		if frame := failedFrame(stack.Frames, r.Code == "process_panic"); frame.Filename != "" {
			r.SourceFile, r.SourceFunction, r.SourceLine = reporting.SafeSourceFile(frame.Filename), reporting.SafeSourceFunction(frame.Function), frame.Lineno
		}
	}
	return r
}

// failedFrame is where a failure happened. A live stack has its innermost call first, and a panic's own function after
// runtime.gopanic; the stack of an earlier crash has it last.
func failedFrame(frames []sentry.Frame, crashed bool) sentry.Frame {
	if crashed {
		if i := slices.IndexFunc(frames, func(f sentry.Frame) bool {
			return f.Function == "runtime.gopanic" || f.Module == "runtime" && f.Function == "gopanic"
		}); i >= 0 {
			frames = frames[i:]
		} else {
			frames = slices.Clone(frames)
			slices.Reverse(frames)
		}
	}
	for _, frame := range frames {
		if frame.Filename != "" && frame.Function != "panic" && frame.Module != "runtime" && !strings.HasPrefix(frame.Function, "runtime.") {
			return frame
		}
	}
	return sentry.Frame{}
}

const (
	maxWaiting   = 32
	firstRetry   = 5 * time.Second
	longestRetry = 5 * time.Minute
	sendTimeout  = 5 * time.Second
	linesEvery   = 10 * time.Second
	maxStateFile = maxWaiting * (MaxBytes + 64)
)

type waitingReport struct {
	Report Report    `json:"report"`
	At     time.Time `json:"at"`
}

// NodeSender carries a node's error events to its server. Reports wait while the server is away, in a file across a
// restart, and are sent when it is back; how many there are in an hour is bounded by the reporter (FloodGuard).
type NodeSender struct {
	mu         sync.Mutex // the fields below
	waiting    []waitingReport
	server     string
	credential string
	client     *http.Client
	path       string
	lines      []reporting.Line
	lost       uint64        // lines that did not arrive and that no line said yet
	sending    chan struct{} // holds one value while a drain runs, which alone takes reports off waiting
	wake       chan struct{}
	open       context.Context // until Close
	end        context.CancelFunc
	running    sync.WaitGroup
}

// NewNodeSender keeps reports until UseServer names their server.
func NewNodeSender() *NodeSender {
	open, end := context.WithCancel(context.Background())
	return &NodeSender{sending: make(chan struct{}, 1), wake: make(chan struct{}, 1), open: open, end: end}
}

// UseServer names the server, the node's credential, the client that reaches it, and the file that keeps what waits.
func (s *NodeSender) UseServer(server, credential string, client *http.Client, path string) {
	var kept []waitingReport
	if info, err := os.Stat(path); err == nil && info.Size() <= maxStateFile {
		if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &kept) != nil {
			kept = nil
		}
	}
	s.mu.Lock()
	first := s.server == ""
	s.server, s.credential, s.client, s.path = strings.TrimRight(server, "/"), credential, client, path
	s.waiting = append(kept, s.waiting...)
	s.waiting = s.waiting[:min(len(s.waiting), maxWaiting)]
	s.mu.Unlock()
	if first {
		s.running.Go(s.run)
		s.running.Go(s.runLines)
	}
}

func (s *NodeSender) run() {
	retry := firstRetry
	for s.open.Err() == nil {
		if s.drain(s.open) == nil {
			retry = firstRetry
			select {
			case <-s.wake:
			case <-s.open.Done():
				return
			}
			continue
		}
		for again := time.After(retry); again != nil; {
			select {
			case <-again:
				again = nil
			case <-s.wake:
				s.save()
			case <-s.open.Done():
				return
			}
		}
		retry = min(2*retry, longestRetry)
	}
}

// SendEvent is called with events past the reporter's filter. A failure's end is not sent. When too many wait, the
// first ones stay: they are closest to the cause.
func (s *NodeSender) SendEvent(event *sentry.Event) {
	if event == nil || event.Type != "" || len(event.Exception) == 0 || event.Level == sentry.LevelInfo {
		return
	}
	report := FromEvent(event)
	if !report.ValidNode() {
		return
	}
	at := event.Timestamp
	if at.IsZero() {
		at = time.Now()
	}
	s.mu.Lock()
	if len(s.waiting) < maxWaiting {
		s.waiting = append(s.waiting, waitingReport{report, at.UTC()})
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

var errNoServer = errors.New("no server to report to yet")

// drain sends what waits, oldest first, up to the first report that does not arrive, and keeps the rest in the file.
func (s *NodeSender) drain(ctx context.Context) error {
	select {
	case s.sending <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.sending }()
	defer s.save()
	for {
		s.mu.Lock()
		if len(s.waiting) == 0 {
			s.mu.Unlock()
			return nil
		}
		next, server, credential, client := s.waiting[0], s.server, s.credential, s.client
		s.mu.Unlock()
		if server == "" {
			return errNoServer
		}
		if err := send(ctx, server, credential, client, next); err != nil {
			return err
		}
		s.mu.Lock()
		s.waiting = s.waiting[1:]
		s.mu.Unlock()
	}
}

func send(ctx context.Context, server, credential string, client *http.Client, next waitingReport) error {
	age := max(time.Since(next.At), 0)
	if age > MaxAge {
		return nil
	}
	return post(ctx, server+NodePath, credential, client, NodeReport{Report: next.Report, AgeSeconds: int64(age / time.Second)})
}

// SendLine keeps a clean log line for the next batch.
func (s *NodeSender) SendLine(line reporting.Line) {
	delete(line.Fields, "error") // like a node's error report: no error text
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.lines) == MaxNodeLines {
		s.lost++
		return
	}
	s.lines = append(s.lines, line)
}

func (s *NodeSender) runLines() {
	tick := time.NewTicker(linesEvery)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			_ = s.sendLines(s.open)
		case <-s.open.Done():
			return
		}
	}
}

// sendLines sends the lines since the last time. They are not kept for a server that is away: the node's journal has them.
func (s *NodeSender) sendLines(ctx context.Context) error {
	s.mu.Lock()
	lines, lost, server, credential, client := s.lines, s.lost, s.server, s.credential, s.client
	if len(lines) == 0 || server == "" {
		s.mu.Unlock()
		return nil
	}
	s.lines, s.lost = nil, 0
	s.mu.Unlock()
	if lost > 0 {
		earlier, _ := strconv.ParseUint(lines[0].Fields[reporting.LinesDropped], 10, 63)
		lines[0].Fields[reporting.LinesDropped] = strconv.FormatUint(earlier+lost, 10)
	}
	err := post(ctx, server+NodeLinesPath, credential, client, NodeLines{Lines: lines})
	if err != nil {
		s.mu.Lock()
		s.lost += lost + uint64(len(lines))
		s.mu.Unlock()
	}
	return err
}

func post(ctx context.Context, address, credential string, client *http.Client, content any) error {
	body, err := json.Marshal(content)
	if err != nil {
		return nil // it can never be sent
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+credential)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	_ = response.Body.Close()
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300, response.StatusCode == http.StatusBadRequest:
		return nil // taken, or never will be
	default:
		return errors.New("the server did not take the report: " + strconv.Itoa(response.StatusCode))
	}
}

// save keeps what waits in the file, for the next process. Not being able to costs only that.
func (s *NodeSender) save() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return
	}
	if len(s.waiting) == 0 {
		_ = os.Remove(s.path)
		return
	}
	data, err := json.Marshal(s.waiting)
	if err != nil {
		return
	}
	temp := s.path + ".new"
	if os.WriteFile(temp, data, 0o600) != nil || os.Rename(temp, s.path) != nil {
		_ = os.Remove(temp)
	}
}

func (s *NodeSender) Configure(sentry.ClientOptions) {}

// FlushWithContext tries once to send what waits; the reports that do not arrive are kept in the file.
func (s *NodeSender) FlushWithContext(ctx context.Context) bool {
	sent := s.drain(ctx) == nil
	return s.sendLines(ctx) == nil && sent
}

func (s *NodeSender) Flush(timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return s.FlushWithContext(ctx)
}

// Close returns when nothing is sent any more: the next sender takes over the file.
func (s *NodeSender) Close() {
	s.end()
	s.running.Wait()
}
