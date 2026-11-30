package previewdispatch

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/previewv1"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// step is one stage of a dispatch. A stage that was started and not finished is measured up to the report,
// which is how long it had been hanging.
type step struct {
	since   time.Time
	spent   time.Duration
	used    bool
	running bool
	failed  bool
}

func (s *step) start(at time.Time) {
	if !s.running {
		s.since, s.running = at, true
	}
	s.used, s.failed = true, false
}

func (s *step) stop(at time.Time, err error) {
	if s.running {
		s.spent += at.Sub(s.since)
		s.running = false
	}
	s.failed = err != nil
}

func (s step) unfinished() bool { return s.running || s.failed }

// milliseconds is -1 for a stage that never started.
func (s step) milliseconds(at time.Time) int64 {
	if !s.used {
		return -1
	}
	spent := s.spent
	if s.running {
		spent += at.Sub(s.since)
	}
	return spent.Milliseconds()
}

// dispatchTiming collects one dispatch's stages. The transport may call the hooks from its own goroutines,
// also after the request has ended.
type dispatchTiming struct {
	mu      sync.Mutex
	started time.Time
	budget  int64 // milliseconds left before the caller's deadline; -1 without one

	resolve, lookup, getConn, dns, connect, tlsShake, write, firstByte step

	sent, gotConn, wrote, answered, reused, wasIdle bool
	idle                                            time.Duration
	remember                                        func(runtimeattachment.EdgeCandidate)
	attempts, lookups                               int
	edgeIP                                          string
	nodes                                           map[string]string // edge address to node ID
	tries                                           []string          // per attempt: edge IP, new or reused, outcome class, milliseconds
}

// tryDone records how one delivery attempt ended. A dispatch makes at most maxAttempts.
func (t *dispatchTiming) tryDone(edgeIP string, reused bool, class string, spent time.Duration) {
	connection := "new"
	if reused {
		connection = "reused"
	}
	if edgeIP == "" {
		edgeIP = "none"
	}
	t.update(func(time.Time) {
		if len(t.tries) < maxAttempts {
			t.tries = append(t.tries, edgeIP+":"+connection+":"+class+":"+strconv.FormatInt(spent.Milliseconds(), 10))
		}
	})
}

func newDispatchTiming(ctx context.Context) *dispatchTiming {
	timing := &dispatchTiming{started: time.Now(), budget: -1}
	if deadline, ok := ctx.Deadline(); ok {
		timing.budget = max(0, deadline.Sub(timing.started).Milliseconds())
	}
	return timing
}

func (t *dispatchTiming) update(change func(time.Time)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	change(time.Now())
}

func (t *dispatchTiming) resolveStarted() { t.update(t.resolve.start) }
func (t *dispatchTiming) resolveDone(err error) {
	t.update(func(at time.Time) { t.resolve.stop(at, err) })
}
func (t *dispatchTiming) sending() { t.update(func(time.Time) { t.sent = true }) }

func hostOnly(address string) string {
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return ""
}

// trace attaches the transport and edge-dialer hooks.
func (t *dispatchTiming) trace(ctx context.Context) context.Context {
	ctx = runtimeattachment.WithDialTrace(ctx, runtimeattachment.DialTrace{
		EdgeLookupStart: func() { t.update(func(at time.Time) { t.lookups++; t.lookup.start(at) }) },
		EdgeLookupDone: func(edges []runtimeattachment.EdgeCandidate, err error) {
			t.update(func(at time.Time) {
				t.lookup.stop(at, err)
				for _, edge := range edges {
					if t.nodes == nil {
						t.nodes = map[string]string{}
					}
					t.nodes[edge.Address] = edge.NodeID
					if t.remember != nil {
						t.remember(edge)
					}
				}
			})
		},
	})
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:  func(string) { t.update(t.getConn.start) },
		DNSStart: func(httptrace.DNSStartInfo) { t.update(t.dns.start) },
		DNSDone:  func(info httptrace.DNSDoneInfo) { t.update(func(at time.Time) { t.dns.stop(at, info.Err) }) },
		ConnectStart: func(_, address string) {
			t.update(func(at time.Time) { t.attempts++; t.edgeIP = hostOnly(address); t.connect.start(at) })
		},
		ConnectDone: func(_, address string, err error) {
			t.update(func(at time.Time) {
				t.connect.stop(at, err)
				if err == nil {
					t.edgeIP = hostOnly(address)
				}
			})
		},
		TLSHandshakeStart: func() { t.update(t.tlsShake.start) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			t.update(func(at time.Time) { t.tlsShake.stop(at, err) })
		},
		GotConn: func(info httptrace.GotConnInfo) {
			t.update(func(at time.Time) {
				t.getConn.stop(at, nil)
				t.gotConn, t.reused, t.wasIdle, t.idle = true, info.Reused, info.WasIdle, info.IdleTime
				if info.Conn != nil && info.Conn.RemoteAddr() != nil {
					t.edgeIP = hostOnly(info.Conn.RemoteAddr().String())
				}
				t.write.start(at)
			})
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			t.update(func(at time.Time) {
				t.write.stop(at, info.Err)
				if info.Err == nil {
					t.wrote = true
					t.firstByte.start(at)
				}
			})
		},
		GotFirstResponseByte: func() {
			t.update(func(at time.Time) { t.answered = true; t.firstByte.stop(at, nil) })
		},
	})
}

// stage names where a failed dispatch stopped. The caller holds mu.
func (t *dispatchTiming) stage() string {
	switch {
	case !t.sent:
		if t.resolve.unfinished() {
			return "route_resolve"
		}
		return "prepare"
	case t.answered:
		return "response"
	case t.wrote:
		return "await_response"
	case t.gotConn:
		return "write_request"
	case t.tlsShake.unfinished():
		return "tls"
	case t.connect.unfinished():
		return "connect"
	case t.dns.unfinished():
		return "dns"
	case t.lookups > 0 && t.attempts == 0:
		return "edge_lookup"
	}
	return "get_connection"
}

func dispatchErrorClass(err error, outcome previewv1.DispatchOutcome) string {
	var dispatch *DispatchError
	switch {
	case err == nil && outcome.State == "failed":
		return "remote_failed"
	case err == nil:
		return "none"
	case errors.As(err, &dispatch):
		return dispatch.Code
	case errors.Is(err, previewtunnelstore.ErrPreviewPublicationDenied):
		return "publication_denied"
	case errors.Is(err, ErrRouteUnavailable):
		return "route_unavailable"
	}
	return "invalid_request"
}

// maxEdgeNodes bounds the remembered edge addresses; a deployment has a handful of edges.
const maxEdgeNodes = 64

func (d *Dispatcher) rememberEdge(edge runtimeattachment.EdgeCandidate) {
	d.edgesMu.Lock()
	defer d.edgesMu.Unlock()
	if d.edges == nil {
		d.edges = map[string]string{}
	}
	if _, known := d.edges[edge.Address]; known || len(d.edges) < maxEdgeNodes {
		d.edges[edge.Address] = edge.NodeID
	}
}

func (d *Dispatcher) edgeNode(address string) string {
	d.edgesMu.Lock()
	defer d.edgesMu.Unlock()
	return d.edges[address]
}

// report writes at most one line per dispatch: every failure, and a success that was slow. It also hands the
// same fields to the failure report. No account, target, URL, token or error text is included.
func (d *Dispatcher) report(ctx context.Context, request previewv1.DispatchRequest, timing *dispatchTiming, outcome previewv1.DispatchOutcome, err error) {
	timing.mu.Lock()
	defer timing.mu.Unlock()
	end := time.Now()
	total := end.Sub(timing.started)
	failed := err != nil || outcome.State == "failed"
	if !failed && total < d.slow {
		return
	}
	stage := "done"
	if err != nil {
		stage = timing.stage()
	}
	class := dispatchErrorClass(err, outcome)
	node := timing.nodes[timing.edgeIP]
	if node == "" {
		node = d.edgeNode(timing.edgeIP) // a pooled connection has no lookup of its own
	}
	numbers := []struct {
		name  string
		value int64
	}{
		{"attempts", int64(timing.attempts)}, {"edge_lookups", int64(timing.lookups)}, {"budget_ms", timing.budget},
		{"conn_idle_ms", timing.idle.Milliseconds()}, {"get_conn_ms", timing.getConn.milliseconds(end)},
		{"route_resolve_ms", timing.resolve.milliseconds(end)}, {"edge_lookup_ms", timing.lookup.milliseconds(end)},
		{"dns_ms", timing.dns.milliseconds(end)}, {"connect_ms", timing.connect.milliseconds(end)},
		{"tls_ms", timing.tlsShake.milliseconds(end)}, {"write_ms", timing.write.milliseconds(end)},
		{"first_byte_ms", timing.firstByte.milliseconds(end)}, {"total_ms", total.Milliseconds()},
	}
	attrs := []any{
		"support_reference", supportreport.ReferenceFromContext(ctx), "correlation_id", request.CorrelationID,
		"machine_id", request.OwnerMachineID, "operation_id", request.OperationID,
		"edge_node_id", node, "edge_ip", timing.edgeIP, "conn_reused", timing.reused, "conn_was_idle", timing.wasIdle,
		"stage", stage, "error_class", class, "tries", strings.Join(timing.tries, " "),
	}
	tags := map[string]string{
		"dispatch_machine_id": request.OwnerMachineID, "dispatch_edge_node_id": node, "dispatch_edge_ip": timing.edgeIP,
		"dispatch_conn_reused": strconv.FormatBool(timing.reused), "dispatch_conn_was_idle": strconv.FormatBool(timing.wasIdle), "dispatch_stage": stage, "dispatch_error_class": class,
		"dispatch_tries": strings.Join(timing.tries, "-"),
	}
	for _, number := range numbers {
		attrs = append(attrs, number.name, number.value)
		tags["dispatch_"+number.name] = strconv.FormatInt(number.value, 10)
	}
	level, message := slog.LevelInfo, "preview dispatch slow"
	if failed {
		level, message = slog.LevelWarn, "preview dispatch failed"
		if err != nil {
			attrs = append(attrs, "cause", reporting.Project(err, reporting.Options{}).Cause)
		}
		var dispatch *DispatchError
		if errors.As(err, &dispatch) {
			dispatch.tags = tags
		}
	}
	logger := d.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Log(context.WithoutCancel(ctx), level, message, attrs...)
}
