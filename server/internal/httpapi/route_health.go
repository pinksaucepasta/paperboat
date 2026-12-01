package httpapi

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

// Route health: a route that keeps failing or answering slowly reports itself. On 2026-12-01 GET /v1/usage timed out
// on 17 of 18 calls and nothing alerted. A route is unhealthy when, over one window with enough requests, more than
// routeHealthBadPercent of them were server errors or slow. It is reported once, and once more when it recovers.
const (
	routeHealthWindow      = 5 * time.Minute
	routeHealthSlow        = 3 * time.Second
	routeHealthMinRequests = 10
	routeHealthBadPercent  = 20
	// routeHealthMaxRoutes is a backstop: keys are registered mux patterns, far fewer than this.
	routeHealthMaxRoutes = 1024
)

// routeHealthBuckets are the upper bounds the reported p90 duration is rounded up to.
var routeHealthBuckets = [...]time.Duration{100 * time.Millisecond, 300 * time.Millisecond, time.Second, routeHealthSlow, 5 * time.Second, 10 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute}

type routeCounter struct {
	// failed counts 5xx answers; slow counts the other answers that took longer than routeHealthSlow. A request is in
	// at most one of the two.
	total, failed, slow atomic.Uint32
	durations           [len(routeHealthBuckets) + 1]atomic.Uint32
	// incident is the support reference of the open incident, "" while healthy; operation is what it was reported as.
	// Both belong to evaluate.
	incident, operation string
}

type routeHealth struct {
	reporter *supportreport.Service
	// slow is routeHealthSlow, shortened by tests.
	slow       time.Duration
	logger     *slog.Logger
	now        func() time.Time
	windowEnd  atomic.Int64
	routes     sync.Map // route pattern -> *routeCounter
	size       atomic.Int32
	evaluating sync.Mutex
}

func newRouteHealth(reporter *supportreport.Service, logger *slog.Logger) *routeHealth {
	return &routeHealth{reporter: reporter, logger: logger, now: time.Now, slow: routeHealthSlow}
}

// observe counts one answered request under its route pattern, never its URL. longLived is a stream, long poll,
// download or hijacked connection, whose duration says nothing about its health. The request that finds the window
// over evaluates it, after its own answer was written; there is no timer.
func (h *routeHealth) observe(route string, status int, elapsed time.Duration, longLived bool) {
	if h == nil {
		return
	}
	now := h.now().UnixNano()
	if end := h.windowEnd.Load(); now >= end && h.windowEnd.CompareAndSwap(end, now+int64(routeHealthWindow)) && end != 0 {
		h.evaluate()
	}
	counter := h.counter(route)
	counter.total.Add(1)
	switch {
	case status >= 500:
		counter.failed.Add(1)
	case !longLived && elapsed > h.slow:
		counter.slow.Add(1)
	}
	bucket := 0
	for bucket < len(routeHealthBuckets) && elapsed > routeHealthBuckets[bucket] {
		bucket++
	}
	counter.durations[bucket].Add(1)
}

func (h *routeHealth) counter(route string) *routeCounter {
	if existing, ok := h.routes.Load(route); ok {
		return existing.(*routeCounter)
	}
	if h.size.Load() >= routeHealthMaxRoutes && route != "unmatched" {
		return h.counter("unmatched")
	}
	value, loaded := h.routes.LoadOrStore(route, &routeCounter{})
	if !loaded {
		h.size.Add(1)
	}
	return value.(*routeCounter)
}

func (h *routeHealth) evaluate() {
	h.evaluating.Lock()
	defer h.evaluating.Unlock()
	h.routes.Range(func(key, value any) bool {
		counter := value.(*routeCounter)
		// An open incident keeps collecting until there are enough requests to judge it, so a quiet route still
		// recovers, and can then be reported again.
		if counter.incident != "" && counter.total.Load() < routeHealthMinRequests {
			return true
		}
		window := routeHealthError{route: key.(string), total: counter.total.Swap(0), failed: counter.failed.Swap(0), slow: counter.slow.Swap(0)}
		var durations [len(routeHealthBuckets) + 1]uint32
		for i := range durations {
			durations[i] = counter.durations[i].Swap(0)
		}
		if window.total < routeHealthMinRequests {
			return true
		}
		window.p90 = routeHealthP90(durations[:])
		bad := uint64(window.failed+window.slow)*100 > uint64(window.total)*routeHealthBadPercent
		switch {
		case bad && counter.incident == "":
			counter.operation = "route_latency"
			if window.failed >= window.slow {
				counter.operation = "route_error"
			}
			counter.incident = supportreport.NewReference()
			h.report(slog.LevelError, "route unhealthy", counter, "http_handler", "service_failed", window, window)
		case !bad && counter.incident != "":
			h.report(slog.LevelInfo, "route recovered", counter, "worker_recovery", "worker_recovered", window, nil)
			counter.incident = ""
		}
		return true
	})
}

// report records the incident or its recovery under one support reference. The event carries only the route pattern,
// counts and a rounded duration.
func (h *routeHealth) report(level slog.Level, message string, counter *routeCounter, stage, code string, window routeHealthError, cause error) {
	ctx := supportreport.WithFailureIdentity(context.Background(), "", "", counter.incident)
	if h.reporter != nil {
		ctx = h.reporter.Context(ctx, counter.incident)
	}
	fault := h.reporter.CaptureFailure(ctx, "paperboat-server", counter.operation, stage, code, cause)
	if h.logger == nil {
		return
	}
	attrs := fault.LogAttrs()
	for key, value := range window.DispatchTags() {
		attrs = append(attrs, key, value)
	}
	h.logger.Log(fault.LogContext(ctx), level, message, attrs...)
}

// routeHealthP90 is the bucket bound at or under which 90% of the window's requests finished.
func routeHealthP90(durations []uint32) string {
	var total, seen uint64
	for _, count := range durations {
		total += uint64(count)
	}
	for i, bound := range routeHealthBuckets {
		seen += uint64(durations[i])
		if seen*10 >= total*9 {
			return strconv.FormatInt(bound.Milliseconds(), 10)
		}
	}
	return "over_" + strconv.FormatInt(routeHealthBuckets[len(routeHealthBuckets)-1].Milliseconds(), 10)
}

// routeHealthError is one unhealthy window. DispatchTags is how its numbers reach the reporter, whose closed tag list
// admits them.
type routeHealthError struct {
	route               string
	total, failed, slow uint32
	p90                 string
}

func (routeHealthError) Error() string { return "route unhealthy" }

func (e routeHealthError) DispatchTags() map[string]string {
	count := func(n uint32) string { return strconv.FormatUint(uint64(n), 10) }
	return map[string]string{"route_template": e.route, "route_total": count(e.total), "route_5xx": count(e.failed), "route_slow": count(e.slow), "route_p90_ms": e.p90}
}
