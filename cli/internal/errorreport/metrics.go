package errorreport

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"
)

// MetricSample contains a projection already checked against the owning registry's
// built-in descriptors. Custom descriptors and private IDs must never reach it.
type MetricSample struct {
	Name   string
	Value  float64
	Labels map[string]string
}

type MetricDescriptor struct {
	Name   string
	Labels map[string]map[string]bool
}

func (r *Reporter) RegisterMetrics(source func() []MetricSample, descriptors []MetricDescriptor) {
	if r == nil || r.client == nil || r.fence.Closed() || !r.metrics || source == nil { // registered even while off, so turning telemetry on later has sources
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sources) < 4 && len(descriptors) <= 256 {
		for _, d := range descriptors {
			labels := map[string]map[string]bool{}
			for k, values := range d.Labels {
				copyValues := map[string]bool{}
				for v, ok := range values {
					copyValues[v] = ok
				}
				labels[k] = copyValues
			}
			r.metricSchema[d.Name] = labels
		}
		r.sources = append(r.sources, source)
	}
}
func (r *Reporter) sampleMetrics() {
	if r.disabled.Load() {
		return
	}
	r.mu.Lock()
	sources := append([]func() []MetricSample(nil), r.sources...)
	r.mu.Unlock()
	all := []MetricSample{}
	for _, source := range sources {
		samples := source()
		if len(samples) > 8192 {
			r.snapshotDropped.Add(uint64(len(samples) - 8192))
			samples = samples[:8192]
		}
		all = append(all, samples...)
	}
	all = r.changedMetricSamples(all, time.Now())
	sort.Slice(all, func(i, j int) bool { return metricSampleKey(all[i]) < metricSampleKey(all[j]) })
	health := make([]MetricSample, 0, 4)
	runtime := make([]MetricSample, 0, len(all))
	seenHealth := map[string]bool{}
	for _, sample := range all {
		if diagnosticHealthMetric(sample.Name) {
			if seenHealth[sample.Name] {
				r.snapshotDropped.Add(1)
				continue
			}
			seenHealth[sample.Name] = true
			health = append(health, sample)
		} else {
			runtime = append(runtime, sample)
		}
	}
	limit := len(runtime)
	if limit > snapshotLimit {
		r.snapshotDropped.Add(uint64(limit - snapshotLimit))
		limit = snapshotLimit
	}
	selected := health
	if len(runtime) > 0 {
		r.mu.Lock()
		start := r.snapshotCursor % len(runtime)
		r.snapshotCursor = (start + limit) % len(runtime)
		r.mu.Unlock()
		for index := 0; index < limit; index++ {
			selected = append(selected, runtime[(start+index)%len(runtime)])
		}
	}
	limit = len(selected)
	for index := 0; index < limit; index++ {
		sample := selected[index]
		if math.IsNaN(sample.Value) || math.IsInf(sample.Value, 0) {
			r.snapshotDropped.Add(1)
			continue
		}
		if !r.beginSubmit(true) {
			r.snapshotDropped.Add(uint64(limit - index))
			return
		}
		meter := sentry.NewMeter(r.context(context.Background()))
		component := "paperboat-daemon"
		if processComponent := r.component.Load(); processComponent != nil {
			component = *processComponent
		}
		attrs := []attribute.Builder{attribute.String("component", component)}
		for k, v := range sample.Labels {
			attrs = append(attrs, attribute.String("dimension."+k, v))
		}
		meter.SetAttributes(attrs...)
		meter.Gauge(sample.Name, sample.Value)
		r.fence.End()
		r.mu.Lock()
		r.metricsSent[metricSampleKey(sample)] = sample.Value
		r.mu.Unlock()
	}

}

// metricRefreshInterval is how often every series is sent again even when unchanged, so a gauge
// does not disappear from dashboards; between refreshes only changed values are sent (P7:
// every 30 s tick sent up to 68 unchanged gauges per process).
const metricRefreshInterval = 15 * time.Minute

// changedMetricSamples keeps the four diagnostic health gauges and the samples whose value differs from
// the last one sent, or all of them when a refresh is due.
func (r *Reporter) changedMetricSamples(all []MetricSample, now time.Time) []MetricSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.metricsSent == nil || len(r.metricsSent) > 16384 || now.Sub(r.metricsRefreshedAt) >= metricRefreshInterval {
		r.metricsSent = map[string]float64{}
		r.metricsRefreshedAt = now
		return all
	}
	changed := all[:0]
	for _, sample := range all {
		if previous, sent := r.metricsSent[metricSampleKey(sample)]; diagnosticHealthMetric(sample.Name) || !sent || previous != sample.Value {
			changed = append(changed, sample)
		}
	}
	return changed
}

func (r *Reporter) runMetrics(interval time.Duration) {
	defer close(r.samplerDone)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			r.ApplyChoice() // safety net for a config change the daemon was not told about
			r.sampleMetrics()
			r.failureTick(false)
		case <-r.samplerStop:
			r.sampleMetrics()
			r.failureTick(true)
			return
		}
	}
}

// The pinned SDK metric queue holds 100 items: reserve 64 rotating cumulative
// samples and four diagnostic health gauges, leaving 32 detail items per minute.
// This bounds a fresh window; an offline exporter can still drop queued SDK items.
const snapshotLimit = 64
const detailMetricLimit = 32

const (
	DiagnosticRecordsDroppedMetric       = "paperboat_diagnostic_records_dropped_total_snapshot"
	DiagnosticRecordsFailedMetric        = "paperboat_diagnostic_records_failed_total_snapshot"
	DiagnosticQueueDroppedMetric         = "paperboat_diagnostic_queue_dropped_total_snapshot"
	DiagnosticPersistenceAvailableMetric = "paperboat_diagnostic_persistence_available"
)

func diagnosticHealthMetric(name string) bool {
	switch name {
	case DiagnosticRecordsDroppedMetric, DiagnosticRecordsFailedMetric, DiagnosticQueueDroppedMetric, DiagnosticPersistenceAvailableMetric:
		return true
	}
	return false
}

func (r *Reporter) SnapshotDropped() uint64 {
	if r == nil {
		return 0
	}
	return r.snapshotDropped.Load()
}
func metricSampleKey(s MetricSample) string {
	keys := make([]string, 0, len(s.Labels))
	for k := range s.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(s.Name)
	for _, k := range keys {
		b.WriteByte('|')
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(s.Labels[k])
	}
	return b.String()
}
