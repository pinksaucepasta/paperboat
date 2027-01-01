package inspector

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// BodyTap copies at most BodyMaxBytes from a stream without blocking or
// buffering the full body. It never returns a tap error and never retains a
// buffer after the caller releases it.
type BodyTap struct {
	mu        sync.Mutex
	buffer    []byte
	truncated bool
	limit     int64
	disabled  bool
	total     int64         // every byte that passed, kept or not
	budget    *atomic.Int64 // the store's in-flight bytes; nil when unaccounted
	charged   int64
}

func (t *BodyTap) Write(payload []byte) (int, error) {
	if t == nil {
		return len(payload), nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.total += int64(len(payload))
	if t.disabled || t.truncated {
		return len(payload), nil
	}
	kept := payload
	if remaining := t.limit - int64(len(t.buffer)); int64(len(kept)) > remaining {
		kept, t.truncated = kept[:remaining], true
	}
	t.appendBounded(kept)
	return len(payload), nil
}

// appendBounded grows the buffer by doubling, up to the tap's limit. When the
// in-flight budget is full the tap keeps what it has and reports truncated.
func (t *BodyTap) appendBounded(payload []byte) {
	needed := len(t.buffer) + len(payload)
	if needed > cap(t.buffer) {
		size := min(max(needed, 2*cap(t.buffer)), int(t.limit))
		grow := int64(size) - t.charged
		if t.budget != nil && t.budget.Add(grow) > InflightMaxBytes {
			t.budget.Add(-grow)
			t.truncated = true
			return
		}
		t.charged += grow
		t.buffer = append(make([]byte, 0, size), t.buffer...)
	}
	t.buffer = append(t.buffer, payload...)
}

func (t *BodyTap) dropLocked() {
	if t.budget != nil {
		t.budget.Add(-t.charged)
	}
	t.charged = 0
	t.buffer = nil
	t.disabled = true
}

// Total is how many bytes passed through the tap, kept or not.
func (t *BodyTap) Total() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.total
}

// TapReader returns a reader that forwards every byte while tapping a bounded
// prefix for capture. Forwarding never waits for capture.
func (t *BodyTap) TapReader(reader io.Reader) io.Reader {
	if t == nil || reader == nil {
		return reader
	}
	return io.TeeReader(reader, t)
}

func (t *BodyTap) Bytes() []byte {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]byte(nil), t.buffer...)
}

// Take transfers the retained prefix and releases the tap buffer.
func (t *BodyTap) Take() ([]byte, bool) {
	if t == nil {
		return nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	buffer, truncated := t.buffer, t.truncated
	t.dropLocked()
	return buffer, truncated
}

func (t *BodyTap) release() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.dropLocked()
	t.mu.Unlock()
}

// RequestBodyTap creates a bounded tap owned by this admitted capture; ResponseBodyTap and RawRequestTap do the same.
// Disabled policy modes retain no bytes. RawRequestTap's
// limit is the whole raw-request ceiling; callers must still include serialized
// request headers in that same ceiling when assembling RawRequest.
func (p *Pending) RequestBodyTap() *BodyTap {
	return p.registerTap(p.newTap(BodyMaxBytes, p != nil && p.policy.CaptureRequestBody))
}

func (p *Pending) ResponseBodyTap() *BodyTap {
	return p.registerTap(p.newTap(BodyMaxBytes, p != nil && p.policy.CaptureResponseBody))
}

func (p *Pending) RawRequestTap(prefix []byte) *BodyTap {
	tap := p.newTap(RawMaxBytes, p != nil && p.policy.CaptureRaw)
	_, _ = tap.Write(prefix)
	return p.registerTap(tap)
}

func (p *Pending) newTap(limit int64, enabled bool) *BodyTap {
	tap := &BodyTap{limit: limit, disabled: !enabled}
	if p != nil {
		tap.budget = p.inflight
	}
	return tap
}

func (p *Pending) RawEnabled() bool { return p != nil && p.policy.CaptureRaw }

// headerBytes estimates sanitized header storage.
func headerBytes(header http.Header) int64 {
	var total int64
	for name, values := range header {
		total += int64(len(name))
		for _, value := range values {
			total += int64(len(value))
		}
	}
	return total
}

func errorCodeOrNone(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return "none"
	}
	if len(code) > 128 {
		return code[:128]
	}
	return code
}

func buildRecord(pending *Pending, policy ResourcePolicy, completed CompletedCapture, now time.Time) *Record {
	started := completed.StartedAt.UTC()
	if started.IsZero() {
		started = pending.StartedAt.UTC()
	}
	finished := completed.FinishedAt.UTC()
	if finished.IsZero() || finished.Before(started) {
		finished = now.UTC()
	}
	method := strings.ToUpper(strings.TrimSpace(completed.Method))
	if method == "" {
		method = "GET"
	}
	if len(method) > 16 {
		method = method[:16]
	}
	sanitizedURL, urlTruncated := SanitizeURL(strings.TrimSpace(completed.RawURL))
	requestHeaders, requestHeaderTruncated := SanitizeHeaders(completed.RequestHeaders)
	responseHeaders, responseHeaderTruncated := SanitizeHeaders(completed.ResponseHeaders)
	headersTruncated := requestHeaderTruncated || responseHeaderTruncated

	requestBody, requestState := sanitizeBody(
		completed.RequestBody, requestHeaders, completed.RequestTruncated, completed.RequestUnsupported,
		policy.CaptureRequestBody)
	responseBody, responseState := sanitizeBody(
		completed.ResponseBody, responseHeaders, completed.ResponseTruncated, completed.ResponseUnsupported,
		policy.CaptureResponseBody)

	// Enforce the 16 KiB metadata cap by dropping response headers first,
	// then request headers, keeping method/URL/status always.
	metadataSize := int64(len(sanitizedURL)+len(method)+512) + headerBytes(requestHeaders) + headerBytes(responseHeaders)
	for metadataSize > MetadataMaxBytes && len(responseHeaders) > 0 {
		dropOneHeader(responseHeaders)
		headersTruncated = true
		metadataSize = int64(len(sanitizedURL)+len(method)+512) + headerBytes(requestHeaders) + headerBytes(responseHeaders)
	}
	for metadataSize > MetadataMaxBytes && len(requestHeaders) > 0 {
		dropOneHeader(requestHeaders)
		headersTruncated = true
		metadataSize = int64(len(sanitizedURL)+len(method)+512) + headerBytes(requestHeaders) + headerBytes(responseHeaders)
	}
	if metadataSize > MetadataMaxBytes && len(sanitizedURL) > 256 {
		sanitizedURL = sanitizedURL[:256]
		urlTruncated = true
		metadataSize = int64(len(sanitizedURL)+len(method)+512) + headerBytes(requestHeaders) + headerBytes(responseHeaders)
	}

	state := StateComplete
	if requestState == StateDropped || responseState == StateDropped {
		state = StateDropped
	}
	if requestState == StateUnsupported || responseState == StateUnsupported {
		state = StateUnsupported
	}
	if requestState == StateTruncated || responseState == StateTruncated {
		state = StateTruncated
	}

	replayIneligible := ""
	switch {
	case !policy.CaptureRaw:
		replayIneligible = "raw_disabled"
	case completed.RequestIncomplete:
		replayIneligible = "request_incomplete"
	case completed.RequestUnsupported || completed.ResponseUnsupported:
		replayIneligible = "stream_unsupported"
	case completed.RawTruncated:
		replayIneligible = "raw_truncated"
	case len(completed.RawRequest) == 0:
		replayIneligible = "raw_missing"
	case int64(len(completed.RawRequest)) > RawMaxBytes:
		replayIneligible = "raw_too_large"
	}

	estimated := metadataSize + int64(len(requestBody)) + int64(len(responseBody))
	if replayIneligible == "" {
		estimated += int64(len(completed.RawRequest))
	}
	record := &Record{
		ID:                 pending.ID,
		ResourceID:         pending.ResourceID,
		ResourceGeneration: completed.ResourceGeneration,
		RouteGeneration:    completed.RouteGeneration,
		TargetGeneration:   completed.TargetGeneration,
		Method:             method,
		URL:                sanitizedURL,
		URLTruncated:       urlTruncated,
		RequestHeaders:     requestHeaders,
		ResponseHeaders:    responseHeaders,
		HeadersTruncated:   headersTruncated,
		RequestBody:        requestBody,
		RequestBodyState:   requestState,
		ResponseBody:       responseBody,
		ResponseBodyState:  responseState,
		ResponseStatus:     completed.ResponseStatus,
		ErrorCode:          errorCodeOrNone(completed.ErrorCode),
		State:              state,
		ReplayIneligible:   replayIneligible,
		StartedAt:          started,
		RespondedAt:        completed.RespondedAt.UTC(),
		FinishedAt:         finished,
		Cut:                completed.Cut,
		RequestBytes:       completed.RequestBytes,
		ResponseBytes:      completed.ResponseBytes,
		EstimatedBytes:     estimated,
		ReplayOf:           completed.ReplayOf,
	}
	if record.ResourceGeneration == 0 {
		record.ResourceGeneration = pending.ResourceGeneration
	}
	if record.RouteGeneration == 0 {
		record.RouteGeneration = pending.RouteGeneration
	}
	if record.TargetGeneration == 0 {
		record.TargetGeneration = pending.TargetGeneration
	}
	return record
}

func dropOneHeader(header http.Header) {
	for name := range header {
		delete(header, name)
		return
	}
}

// sanitizeBody applies the opt-in policy: disabled modes report dropped
// without storing bytes and unsupported streams report unsupported. Every
// other body is stored as sent (binary and non-UTF-8 bytes included; the wire
// layer labels the encoding), compressed bodies decoded (gzip, deflate, zstd, br),
// and a body over BodyMaxBytes keeps its prefix and reports truncated.
func sanitizeBody(body []byte, header http.Header, truncated, unsupported, enabled bool) ([]byte, CaptureState) {
	if unsupported {
		return nil, StateUnsupported
	}
	if !enabled {
		return nil, StateDropped
	}
	if decoded, more := decodeBounded(body, header.Get("Content-Encoding")); decoded != nil {
		body, truncated = decoded, truncated || more
	}
	if int64(len(body)) > BodyMaxBytes {
		body, truncated = body[:BodyMaxBytes], true
	}
	if truncated {
		if prefix := textPrefix(body, len(body)); TextBody(prefix) {
			body = prefix
		}
		return append([]byte(nil), body...), StateTruncated
	}
	if len(body) == 0 {
		return nil, StateComplete
	}
	return append([]byte(nil), body...), StateComplete
}

// decodeBounded returns the first BodyMaxBytes of the decompressed body and
// whether more followed. An encoding it does not know, or a body that is not
// in it (a replayed record already holds decoded bytes), returns nil so the
// caller keeps the original; a truncated stream returns what it decoded with
// more=true.
func decodeBounded(body []byte, encoding string) (decoded []byte, more bool) {
	var reader io.Reader
	var err error
	encoding = strings.ToLower(strings.TrimSpace(encoding))
	switch encoding {
	case "gzip":
		reader, err = gzip.NewReader(bytes.NewReader(body))
	case "deflate":
		reader, err = zlib.NewReader(bytes.NewReader(body))
	case "zstd":
		var decoder *zstd.Decoder
		decoder, err = zstd.NewReader(bytes.NewReader(body), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(8<<20))
		if err == nil {
			defer decoder.Close()
			reader = decoder
		}
	case "br":
		reader = brotli.NewReader(bytes.NewReader(body))
	default:
		return nil, false
	}
	if err != nil {
		return nil, false
	}
	decoded, err = io.ReadAll(io.LimitReader(reader, BodyMaxBytes+1))
	// Brotli has no signature: bytes that are not in it may decode to a little nonsense before the error.
	if err != nil && (len(decoded) == 0 || encoding == "br" && !errors.Is(err, io.ErrUnexpectedEOF)) {
		return nil, false
	}
	return decoded, err != nil || int64(len(decoded)) > BodyMaxBytes
}
