package reporting

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// beginSubmit fences only bounded SDK enqueue work, never an operation lifetime.
func (r *Reporter) beginSubmit() bool {
	if r == nil || !r.enabled || r.client == nil {
		return false
	}
	return r.fence.Begin(false)
}

// CloseContext uses one whole shutdown budget. Drained is local SDK completion,
// not a successful HTTP response or proof of Sentry ingestion.
func (r *Reporter) CloseContext(ctx context.Context) {
	if r == nil || !r.enabled || r.client == nil {
		return
	}
	r.fence.Close(ctx, flushTimeout, nil, func(flushCtx context.Context) bool {
		flushed := r.client.FlushWithContext(flushCtx)
		r.client.Close()
		return flushed
	})
}

func (r *Reporter) FlushStatus() string {
	if r == nil || !r.enabled || r.client == nil {
		return "disabled"
	}
	return r.fence.Status()
}

// SDKSubmissionsDropped counts late submissions rejected by the shutdown fence.
// SDK internal buffer losses and failed HTTP attempts are separate quantities.
func (r *Reporter) SDKSubmissionsDropped() uint64 {
	if r == nil {
		return 0
	}
	return r.fence.Dropped()
}

// SDKHTTPFailures counts failed export HTTP attempts, not exact lost signals.
func (r *Reporter) SDKHTTPFailures() uint64 {
	if r == nil {
		return 0
	}
	return r.httpFailures.Load()
}

// ExportRefusal is why the tracker last refused an export, as "<status>" or "<status>:<reason>" (the reason code of its
// X-Sentry-Rate-Limits answer, e.g. "429:error_usage_exceeded"); "" when the last answer was accepted or there was
// none. Without it a tracker that refuses everything looks like a service with nothing to report.
func (r *Reporter) ExportRefusal() string {
	if r == nil {
		return ""
	}
	return RefusalText(&r.refusal)
}

// RefusalText is the refusal a service keeps in refusal, "" when none.
func RefusalText(refusal *atomic.Pointer[string]) string {
	if text := refusal.Load(); text != nil {
		return *text
	}
	return ""
}

type sdkHTTPObserver struct {
	next     http.RoundTripper
	failures *atomic.Uint64
	refusal  *atomic.Pointer[string]
}

func (t sdkHTTPObserver) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(req)
	if err != nil || response == nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		t.failures.Add(1)
	}
	if err == nil && response != nil { // a network error says nothing about the tracker's answer
		t.refusal.Store(Refusal(response))
	}
	return response, err
}

var refusalReason = lazyre.New(`\A[a-z0-9_]{1,64}\z`)

// Refusal is the bounded summary of a non-2xx tracker answer: its status and the reason code of the first rate limit
// ("429:error_usage_exceeded"); nil for an accepted one. The one parser every service and the CLI use.
func Refusal(response *http.Response) *string {
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	refusal := strconv.Itoa(response.StatusCode)
	// retry_after:categories:scope:reason_code[:namespaces], comma separated.
	first, _, _ := strings.Cut(response.Header.Get("X-Sentry-Rate-Limits"), ",")
	if parts := strings.Split(first, ":"); len(parts) >= 4 && refusalReason.MatchString(parts[3]) {
		refusal += ":" + parts[3]
	}
	return &refusal
}
