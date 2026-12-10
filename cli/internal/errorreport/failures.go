package errorreport

import (
	"context"
	"runtime"
	"sort"
	"sync"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"
)

// FailureMetric counts failures by reason (component, operation, stage, code, cause, outcome). The daemon
// keeps the counts locally and sends only the increase since the last upload, like Tailscale's
// clientmetric deltas, so "failures by reason per release" can be read in GlitchTip without the
// user reporting anything. Every label is a fixed code from the fault catalog: never an address,
// hostname, path, email or user content.
const FailureMetric = "paperboat.failure.count"

const (
	// failureKeysLimit bounds the distinct reasons held between uploads; further reasons are
	// counted in FailuresDropped instead.
	failureKeysLimit = 256
	// failureUploadLimit is how many reasons one upload sends; the rest wait for the next one,
	// so a burst never fills the SDK metric queue.
	failureUploadLimit = 32
	// failureUploadEvery is the number of 30 s sampler ticks between uploads (5 minutes).
	failureUploadEvery = 10
)

type failureKey struct{ component, operation, stage, code, cause, outcome string }

type failureTally struct {
	mu      sync.Mutex
	counts  map[failureKey]uint64
	dropped uint64
	ticks   int
}

// tallyFailure records one failure. It only takes a short lock and never does I/O.
func (r *Reporter) tallyFailure(f Fault) {
	if r == nil || r.client == nil || r.disabled.Load() || !r.metrics || f.Outcome == "" || f.Outcome == "succeeded" {
		return
	}
	key := failureKey{f.Component, f.Operation, faultStage(f.Stage), faultCode(f.Code), f.Cause, f.Outcome}
	t := &r.failures
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.counts == nil {
		t.counts = map[failureKey]uint64{}
	}
	if _, ok := t.counts[key]; !ok && len(t.counts) >= failureKeysLimit {
		t.dropped++
		return
	}
	t.counts[key]++
}

// FailuresDropped reports failures not counted because too many distinct reasons were pending.
func (r *Reporter) FailuresDropped() uint64 {
	if r == nil {
		return 0
	}
	r.failures.mu.Lock()
	defer r.failures.mu.Unlock()
	return r.failures.dropped
}

// failureTick is called on every sampler tick; it uploads every failureUploadEvery ticks, and always
// when final (shutdown).
func (r *Reporter) failureTick(final bool) {
	r.failures.mu.Lock()
	r.failures.ticks++
	due := final || r.failures.ticks%failureUploadEvery == 0
	r.failures.mu.Unlock()
	if due {
		r.uploadFailures()
	}
}

// uploadFailures sends up to failureUploadLimit pending deltas and keeps the rest for the next
// upload. Sending only enqueues into the SDK; a slow or unreachable GlitchTip never blocks it.
func (r *Reporter) uploadFailures() {
	t := &r.failures
	t.mu.Lock()
	keys := make([]failureKey, 0, len(t.counts))
	for k := range t.counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return t.counts[keys[i]] > t.counts[keys[j]] })
	if len(keys) > failureUploadLimit {
		keys = keys[:failureUploadLimit]
	}
	batch := make(map[failureKey]uint64, len(keys))
	for _, k := range keys {
		batch[k] = t.counts[k]
		delete(t.counts, k)
	}
	t.mu.Unlock()
	for _, k := range keys {
		if !r.beginSubmit(true) {
			return
		}
		meter := sentry.NewMeter(r.context(context.Background()))
		meter.SetAttributes(
			attribute.String("component", k.component), attribute.String("operation", k.operation),
			attribute.String("stage", k.stage), attribute.String("code", k.code), attribute.String("cause", k.cause),
			attribute.String("outcome", k.outcome), attribute.String("os", runtime.GOOS),
		)
		meter.Count(FailureMetric, int64(batch[k]))
		r.fence.End()
	}
}

// failureAttributes keeps the failure-metric labels the generic metric scrubber drops; each must be
// a catalog value.
func failureAttributes(in, out map[string]attribute.Value) {
	if v, ok := in["stage"]; ok && faultStage(v.AsString()) == v.AsString() {
		out["stage"] = v
	}
	if v, ok := in["code"]; ok && faultCode(v.AsString()) == v.AsString() {
		out["code"] = v
	}
	if v, ok := in["cause"]; ok && ValidCause(v.AsString()) {
		out["cause"] = v
	}
	if v, ok := in["os"]; ok {
		switch v.AsString() {
		case "linux", "darwin", "windows", "freebsd":
			out["os"] = v
		}
	}
}
