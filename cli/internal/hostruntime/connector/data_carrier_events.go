package connector

// Data-carrier lifecycle log. When a visitor's connection drops, the edge's log shows its side only; these lines are
// the host's: one per carrier event, in the service log (journalctl on Linux, the hostd log on macOS and Windows).
//
// Path: this file hands each event to the process logger (slog, through diagnosticlog so no carrier path waits for a
// log). Carriers live in the runtime worker, whose stderr hostd keeps only as a crash tail: the worker's handler
// renders the event with WriteCarrierEvent, and hostd passes those lines on to its own stderr (NewCarrierEventSplitter).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	yamux "github.com/libp2p/go-yamux/v5"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/quicend"
)

const (
	// CarrierEventMessage is the log message of every carrier lifecycle record.
	CarrierEventMessage = "data carrier event"
	// carrierEventPrefix starts a rendered line; hostd forwards a worker's lines by it.
	carrierEventPrefix  = "pb data-carrier "
	carrierEventLineMax = 1024
	carrierEventOwner   = "/internal/hostruntime/connector."
)

// The keys a rendered line may carry, in the order they are written.
var carrierEventKeys = []string{"event", "carrier", "replaced", "route", "edge_node", "edge_ip", "session", "previous_session", "transport", "reason", "cause", "open_streams", "age_s", "generation", "process_generation", "suppressed"}

// Lines per minute: for one carrier, and for the whole process so that carriers replaced in a loop cannot fill a log.
// A close is never held back by the per-carrier limit (a carrier closes once) and has a higher process limit.
const (
	carrierEventsPerCarrier = 12
	carrierEventsPerProcess = 60
	carrierClosesPerProcess = 120
	carrierEventsTracked    = 256
)

type carrierEventLimiter struct {
	mu         sync.Mutex
	window     time.Time
	total      int
	perCarrier map[string]int
	suppressed int
}

var carrierEvents carrierEventLimiter

// admit reports whether a line for key may be written, with the number of lines dropped since the last one written.
func (l *carrierEventLimiter) admit(key string, closing bool, now time.Time) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perCarrier == nil || now.Sub(l.window) >= time.Minute || len(l.perCarrier) >= carrierEventsTracked {
		if now.Sub(l.window) >= time.Minute {
			l.window, l.total = now, 0
		}
		l.perCarrier = make(map[string]int)
	}
	limit := carrierEventsPerProcess
	if closing {
		limit = carrierClosesPerProcess
	}
	if l.total >= limit || !closing && l.perCarrier[key] >= carrierEventsPerCarrier {
		l.suppressed++
		return 0, false
	}
	l.total++
	l.perCarrier[key]++
	suppressed := l.suppressed
	l.suppressed = 0
	return suppressed, true
}

const (
	carrierEventOpen          = "open"
	carrierEventReplace       = "replace"
	carrierEventDrain         = "drain"
	carrierEventClose         = "close"
	carrierEventEpochChange   = "epoch_change"
	carrierEventDrainRetired  = "retired"
	carrierEventDrainByTheOld = "edge_draining"
)

// CarrierEvent is one lifecycle event reported by a carrier's owner (attach, detach, drain, session change).
type CarrierEvent struct {
	Event  string
	Route  string
	Reason string
	// PreviousSessionID is hashed before it is logged.
	PreviousSessionID string
}

type carrierPeer struct {
	edgeNode, edgeIP string
	transport        Transport
}

// carrierSessionHash names a session in the log without writing its identifier.
func carrierSessionHash(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(sessionID))
	return hex.EncodeToString(sum[:6])
}

type carrierEventDetail struct {
	CarrierEvent
	carrier, replaced, cause string
	peer                     carrierPeer
	identity                 DataCarrierIdentity
	openStreams              int64
	age                      time.Duration
}

func emitCarrierEvent(d carrierEventDetail) {
	key := d.carrier
	if key == "" {
		key = d.identity.SessionID
	}
	suppressed, ok := carrierEvents.admit(key, d.Event == carrierEventClose, time.Now())
	if !ok {
		return
	}
	args := make([]any, 0, 2*len(carrierEventKeys))
	text := func(name, value string) {
		if value != "" {
			args = append(args, name, value)
		}
	}
	text("event", d.Event)
	text("carrier", d.carrier)
	text("replaced", d.replaced)
	text("route", d.Route)
	text("edge_node", d.peer.edgeNode)
	text("edge_ip", d.peer.edgeIP)
	text("session", carrierSessionHash(d.identity.SessionID))
	text("previous_session", carrierSessionHash(d.PreviousSessionID))
	text("transport", string(d.peer.transport))
	text("reason", d.Reason)
	text("cause", d.cause)
	args = append(args, "open_streams", d.openStreams, "age_s", int64(d.age/time.Second))
	if d.identity.Generation != 0 {
		args = append(args, "generation", d.identity.Generation, "process_generation", d.identity.ProcessGeneration)
	}
	if suppressed != 0 {
		args = append(args, "suppressed", suppressed)
	}
	diagnosticlog.TryInfo(CarrierEventMessage, args...)
}

func (c *DataCarrier) detail(event CarrierEvent) carrierEventDetail {
	d := carrierEventDetail{CarrierEvent: event, carrier: c.id, identity: c.identity, openStreams: max(c.active.Load(), 0)}
	if peer := c.peer.Load(); peer != nil {
		d.peer = *peer
	}
	if !c.started.IsZero() {
		d.age = time.Since(c.started)
	}
	return d
}

// LogEvent writes one line for each carrier the pool holds, or one line naming the session when it holds none.
func (p *DataCarrierPool) LogEvent(event CarrierEvent) {
	if p == nil {
		return
	}
	p.mu.RLock()
	carriers := make([]*DataCarrier, 0, len(p.carriers))
	for _, pooled := range p.carriers {
		if pooled != nil && pooled.carrier != nil {
			carriers = append(carriers, pooled.carrier)
		}
	}
	identity, edge := p.config.Session, p.config.EdgeID
	p.mu.RUnlock()
	if len(carriers) == 0 {
		emitCarrierEvent(carrierEventDetail{CarrierEvent: event, identity: identity, peer: carrierPeer{edgeNode: edge}})
		return
	}
	for _, carrier := range carriers {
		emitCarrierEvent(carrier.detail(event))
	}
}

// LogEvent is DataCarrierPool.LogEvent for an active carrier.
func (a *ActiveDataCarrier) LogEvent(event CarrierEvent) {
	if a != nil {
		a.Pool().LogEvent(event)
	}
}

// remoteIP is the address a dialed link or session reached, without its port.
func remoteIP(dialed any) string {
	connection, ok := dialed.(interface{ RemoteAddr() net.Addr })
	if !ok {
		return ""
	}
	address := connection.RemoteAddr()
	if address == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(address.String())
	if err != nil {
		return ""
	}
	return host
}

// carrierCause names a transport or multiplexer error in a fixed vocabulary (shared/quicend's, which the edge logs
// too); the error's own text is never logged.
func carrierCause(err error) string {
	var goaway *yamux.GoAwayError
	var network net.Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &goaway):
		if goaway.Remote {
			return "closed_by_peer"
		}
		return "closed_locally"
	case errors.Is(err, yamux.ErrKeepAliveTimeout):
		return "keepalive_timeout"
	case errors.Is(err, yamux.ErrConnectionWriteTimeout):
		return "write_stall"
	}
	if cause := quicend.Cause(err); cause != "other" {
		return cause
	}
	if remote, ok := http3PeerError(err); ok {
		if remote {
			return "closed_by_peer"
		}
		return "closed_locally"
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection_reset"
	case errors.Is(err, syscall.EPIPE):
		return "broken_pipe"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	case errors.Is(err, io.EOF):
		return "eof"
	case errors.Is(err, net.ErrClosed):
		return "connection_closed"
	case errors.As(err, &network) && network.Timeout():
		return "network_timeout"
	case errors.Is(err, ErrDataCarrierClosed), errors.Is(err, yamux.ErrSessionShutdown):
		return ""
	}
	// net/http does not export its HTTP/2 error types.
	switch text := err.Error(); {
	case strings.Contains(text, "GOAWAY"):
		return "closed_by_peer"
	case strings.Contains(text, "stream error"):
		return "stream_reset"
	}
	return "other"
}

// WriteCarrierEvent renders a carrier record as one line on w and ignores every other record. Only the known keys are
// written, and only identifier characters of their values, so nothing else a record carries can reach a service log.
func WriteCarrierEvent(w io.Writer, record slog.Record) {
	if w == nil || record.Message != CarrierEventMessage || record.PC == 0 {
		return
	}
	frame, _ := runtime.CallersFrames([]uintptr{record.PC}).Next()
	if !strings.Contains(frame.Function, carrierEventOwner) {
		return
	}
	values := make(map[string]string, len(carrierEventKeys))
	record.Attrs(func(attr slog.Attr) bool {
		var value string
		switch attr.Value.Kind() {
		case slog.KindString:
			value = attr.Value.String()
		case slog.KindInt64:
			value = strconv.FormatInt(attr.Value.Int64(), 10)
		case slog.KindUint64:
			value = strconv.FormatUint(attr.Value.Uint64(), 10)
		}
		values[attr.Key] = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.:-", r) {
				return r
			}
			return -1
		}, value[:min(len(value), 128)])
		return true
	})
	var line strings.Builder
	line.WriteString(carrierEventPrefix + "time=" + record.Time.UTC().Format("2006-01-02T15:04:05.000Z") + " level=INFO")
	for _, key := range carrierEventKeys {
		if value := values[key]; value != "" && line.Len()+len(key)+len(value)+3 <= carrierEventLineMax {
			line.WriteString(" " + key + "=" + value)
		}
	}
	line.WriteByte('\n')
	_, _ = io.WriteString(w, line.String())
}

type carrierEventSplitter struct {
	events, rest io.Writer
	// held is a line that so far matches the prefix; passing means the current line does not.
	held    []byte
	passing bool
}

// NewCarrierEventSplitter takes a runtime worker's stderr: whole carrier lines go to events (hostd's own service
// log), every other byte goes to rest as it arrives (the crash tail). Writes never fail, so a log that cannot be
// written never breaks the worker's stderr pipe. It is for the one goroutine that copies that pipe.
func NewCarrierEventSplitter(events, rest io.Writer) io.Writer {
	return &carrierEventSplitter{events: events, rest: rest}
}

func (s *carrierEventSplitter) Write(p []byte) (int, error) {
	written := len(p)
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n') + 1
		complete := end > 0
		if !complete {
			end = len(p)
		}
		chunk := p[:end]
		p = p[end:]
		if !s.passing {
			s.held = append(s.held, chunk...)
			head := min(len(s.held), len(carrierEventPrefix))
			if string(s.held[:head]) == carrierEventPrefix[:head] && len(s.held) <= carrierEventLineMax+1 {
				if complete {
					out := s.rest
					if head == len(carrierEventPrefix) {
						out = s.events
					}
					_, _ = out.Write(s.held)
					s.held = s.held[:0]
				}
				continue
			}
			_, _ = s.rest.Write(s.held)
			s.held = s.held[:0]
		} else {
			_, _ = s.rest.Write(chunk)
		}
		s.passing = !complete
	}
	return written, nil
}
