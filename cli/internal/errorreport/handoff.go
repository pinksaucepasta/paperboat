package errorreport

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"
)

// Exit hand-off. A short-lived `pb` used to wait at exit for the HTTPS POST of its diagnostics (~0.68 s to Sentry from
// staging). A process that called HoldForHandoff keeps the SDK's envelope POSTs at the HTTP layer instead (exitHold),
// and at exit the CLI gives the bytes to the local daemon, which forwards them with its own client (AcceptHandoff).
// Only when no daemon takes them (not installed, refused, too slow, too large) does the process send them itself,
// bounded as before: that is the one path without a daemon, not a hidden fallback. A held request is never kept
// longer than heldReleaseAfter, so a long command and a killed process lose nothing they did not lose before.
const (
	// MaxHandoffBytes bounds the envelope bytes of one hand-off; more is posted in-process.
	MaxHandoffBytes = 128 << 10
	// MaxHandoffEnvelopes bounds the envelopes of one hand-off (one process queues at most queueCapacity).
	MaxHandoffEnvelopes = 8
	// handoffQueue and handoffQueueBytes bound what the daemon holds (envelopes queued or being posted, and their
	// bytes), and handoffEnvelopesPerMinute and handoffBytesPerMinute what it forwards, for all CLI processes together;
	// past any of them it refuses and the CLI sends in-process. A burst of 60 back-to-back commands (2-3 envelopes of
	// ~5 KB each, ~180 envelopes) fits all four; handoffWorkers post at once because one poster (~165 ms per POST)
	// drains slower than quick exits arrive. The rate counts envelopes and bytes, not hand-offs: one hand-off may carry
	// MaxHandoffEnvelopes envelopes and MaxHandoffBytes bytes.
	handoffQueue              = 256
	handoffQueueBytes         = 16 * MaxHandoffBytes
	handoffWorkers            = 4
	handoffEnvelopesPerMinute = 600
	handoffBytesPerMinute     = 4 * handoffQueueBytes
	heldReleaseAfter          = 3 * time.Second
)

// ErrHandoffRefused is the daemon's answer to a hand-off it will not forward (reporting off, invalid, busy).
var ErrHandoffRefused = errors.New("reporting hand-off refused")

type heldRequest struct {
	url    string
	header http.Header
	body   []byte
}

// exitHold sits above the SDK's HTTP transport. While holding, it keeps each envelope POST (up to the hand-off
// bounds in all) and answers it 200 at once; everything else goes to next.
type exitHold struct {
	next    http.RoundTripper
	mu      sync.Mutex
	holding bool
	size    int
	held    []heldRequest
	timer   *time.Timer
	// after is how long a held request waits before it is posted anyway; zero means heldReleaseAfter.
	after time.Duration
	// sending counts the takes not yet done (releases and sends under way), under mu. Not a WaitGroup: the timer's
	// release can start a take while an exit's wait is already running, which a WaitGroup forbids at counter zero.
	sending int
	idle    chan struct{} // closed when sending reaches zero; made by a wait
}

// begin counts a take that done will end.
func (h *exitHold) begin() {
	h.mu.Lock()
	h.sending++
	h.mu.Unlock()
}

// done ends a take.
func (h *exitHold) done() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sending--; h.sending == 0 && h.idle != nil {
		close(h.idle)
		h.idle = nil
	}
}

func (h *exitHold) RoundTrip(req *http.Request) (*http.Response, error) {
	if h.hold(req) {
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
	}
	return h.next.RoundTrip(req)
}

func (h *exitHold) hold(req *http.Request) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.holding || req.Method != http.MethodPost || req.Body == nil || req.ContentLength <= 0 || h.size+int(req.ContentLength) > MaxHandoffBytes || len(h.held) >= MaxHandoffEnvelopes {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, req.ContentLength+1))
	_ = req.Body.Close()
	if err != nil || int64(len(body)) != req.ContentLength {
		return false // the body is consumed: the SDK sees a send failure, as for any failed POST
	}
	h.size += len(body)
	h.held = append(h.held, heldRequest{url: req.URL.String(), header: req.Header.Clone(), body: body})
	if h.timer == nil {
		h.timer = time.AfterFunc(cmp.Or(h.after, heldReleaseAfter), h.release)
	}
	return true
}

// take returns what is held and clears it; stop ends holding.
func (h *exitHold) take(stop bool) []heldRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	if stop {
		h.holding = false
	}
	if h.timer != nil {
		h.timer.Stop()
		h.timer = nil
	}
	held := h.held
	h.held, h.size = nil, 0
	if len(held) > 0 {
		h.sending++
	}
	return held
}

// release posts what has been held for heldReleaseAfter and keeps holding.
func (h *exitHold) release() {
	if held := h.take(false); len(held) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), flushLimit)
		defer cancel()
		h.send(ctx, held)
	}
}

// send posts held through next (the failure-counting transport), within ctx and flushLimit. It ends a take.
func (h *exitHold) send(ctx context.Context, held []heldRequest) {
	defer h.done()
	client := &http.Client{Transport: h.next, Timeout: flushLimit}
	for _, item := range held {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, item.url, bytes.NewReader(item.body))
		if err != nil {
			continue
		}
		request.Header = item.header
		if response, err := client.Do(request); err == nil {
			_ = response.Body.Close()
		}
	}
}

// wait waits for the sends under way, until ctx ends.
func (h *exitHold) wait(ctx context.Context) {
	h.mu.Lock()
	if h.sending == 0 {
		h.mu.Unlock()
		return
	}
	if h.idle == nil {
		h.idle = make(chan struct{})
	}
	idle := h.idle
	h.mu.Unlock()
	select {
	case <-idle:
	case <-ctx.Done():
	}
}

// HoldForHandoff makes this process keep what the SDK would POST until FlushHandingOff (or Flush, which posts it).
// Only a short-lived CLI process calls it.
func (r *Reporter) HoldForHandoff() {
	if r != nil && r.hold != nil {
		r.hold.mu.Lock()
		r.hold.holding = true
		r.hold.mu.Unlock()
	}
}

// FlushHandingOff is Flush for a process that called HoldForHandoff: what the SDK would POST at shutdown is given to
// handOff (the local daemon) and sent here only when handOff fails or is nil. handOff must bound its own time.
func (r *Reporter) FlushHandingOff(ctx context.Context, handOff func(context.Context, [][]byte) error) {
	if r == nil || r.client == nil || r.hold == nil {
		r.Flush(ctx)
		return
	}
	r.flushHolding(ctx)
	if r.disabled.Load() { // telemetry went off while these were held: do not hand them to the daemon
		if held := r.hold.take(true); len(held) > 0 {
			r.hold.done()
		}
		return
	}
	if held := r.hold.take(true); len(held) > 0 {
		r.handOffOrSend(ctx, held, handOff)
	}
	r.hold.wait(ctx) // a release the timer started during the flush is part of what exit waits for
}

// handOffOrSend gives held to the daemon, or posts it here when there is none or it did not take them. It ends a take.
func (r *Reporter) handOffOrSend(ctx context.Context, held []heldRequest, handOff func(context.Context, [][]byte) error) {
	if handOff != nil {
		bodies := make([][]byte, len(held))
		for i, item := range held {
			bodies[i] = item.body
		}
		if handOff(ctx, bodies) == nil {
			r.hold.done()
			return
		}
	}
	r.hold.send(ctx, held)
}

// forwarder is the daemon half: handoffWorkers workers send the accepted envelopes (in no fixed order).
type forwarder struct {
	once    sync.Once
	queue   chan []byte
	pending sync.WaitGroup
	bytes   atomic.Int64 // envelope bytes accepted and not yet posted; only AcceptHandoff, under r.mu, adds
}

// AcceptHandoff queues envelopes a local CLI process captured, to be sent to this process's own backend. Nothing is
// taken from the sender but the bytes: the destination, key and headers are this reporter's; an envelope made for
// another DSN, with an unknown item type or a malformed frame, is refused as a whole.
func (r *Reporter) AcceptHandoff(envelopes [][]byte) error {
	if !r.Enabled() || len(envelopes) == 0 || len(envelopes) > MaxHandoffEnvelopes {
		return ErrHandoffRefused
	}
	dsn, err := sentry.NewDsn(r.client.Options().Dsn)
	if err != nil {
		return ErrHandoffRefused
	}
	total := 0
	for _, envelope := range envelopes {
		total += len(envelope)
		if total > MaxHandoffBytes || validEnvelope(envelope, dsn.String()) != nil {
			return ErrHandoffRefused
		}
	}
	// One lock covers the checks and the enqueue: a 204 means every envelope is queued and Flush will wait for it
	// (forwardClosed), and a refusal queued none, so the sender's own post never duplicates one.
	r.mu.Lock()
	defer r.mu.Unlock()
	if startMinute(&r.handoffWindow, time.Now()) {
		r.handoffEnvelopes, r.handoffBytes = 0, 0
	}
	if r.forwardClosed || r.handoffEnvelopes+len(envelopes) > handoffEnvelopesPerMinute ||
		r.handoffBytes+total > handoffBytesPerMinute {
		return ErrHandoffRefused
	}
	r.forward.once.Do(func() {
		r.forward.queue = make(chan []byte, handoffQueue)
		for i := 0; i < handoffWorkers; i++ {
			go r.forwardLoop(dsn)
		}
	})
	// Workers only lower the byte count, so this check under r.mu cannot be overtaken by an enqueue.
	if cap(r.forward.queue)-len(r.forward.queue) < len(envelopes) || r.forward.bytes.Load()+int64(total) > handoffQueueBytes {
		return ErrHandoffRefused
	}
	r.handoffEnvelopes += len(envelopes)
	r.handoffBytes += total
	r.forward.bytes.Add(int64(total))
	for _, envelope := range envelopes {
		r.forward.pending.Add(1)
		r.forward.queue <- envelope // never blocks: this is the only sender, under r.mu, and there is room
	}
	return nil
}

func (r *Reporter) forwardLoop(dsn *sentry.Dsn) {
	client := &http.Client{Transport: r.hold, Timeout: flushLimit}
	agent := "sentry.go/" + sentry.SDKVersion
	auth := "Sentry sentry_version=7, sentry_client=" + agent + ", sentry_key=" + dsn.GetPublicKey()
	for envelope := range r.forward.queue {
		request, err := http.NewRequest(http.MethodPost, dsn.GetAPIURL().String(), bytes.NewReader(envelope))
		if err == nil {
			request.Header.Set("User-Agent", agent)
			request.Header.Set("Content-Type", "application/x-sentry-envelope")
			request.Header.Set("X-Sentry-Auth", auth)
			if response, err := client.Do(request); err == nil {
				_ = response.Body.Close()
			}
		}
		r.forward.bytes.Add(-int64(len(envelope)))
		r.forward.pending.Done()
	}
}

// waitForwards waits for the accepted envelopes and the released held ones to be sent, until ctx ends.
func (r *Reporter) waitForwards(ctx context.Context) {
	if r.hold != nil {
		r.hold.wait(ctx)
	}
	done := make(chan struct{})
	go func() { r.forward.pending.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// validEnvelope checks the frame the SDK writes: a header line naming dsn, then items, each a header line with an
// allowed type and a payload (the declared length, or one line).
func validEnvelope(envelope []byte, dsn string) error {
	reader := bufio.NewReader(bytes.NewReader(envelope))
	line, err := reader.ReadBytes('\n')
	var header struct {
		DSN string `json:"dsn"`
	}
	if err != nil || json.Unmarshal(line, &header) != nil || header.DSN != dsn {
		return errors.New("envelope header")
	}
	items := 0
	for {
		line, err = reader.ReadBytes('\n')
		if err == io.EOF && len(line) == 0 {
			break
		}
		var item struct {
			Type   string `json:"type"`
			Length *int   `json:"length"`
		}
		if err != nil || json.Unmarshal(line, &item) != nil || !allowedEnvelopeItem(item.Type) {
			return errors.New("envelope item")
		}
		if item.Length != nil {
			if *item.Length < 0 || *item.Length > len(envelope) {
				return errors.New("envelope item length")
			}
			if _, err := io.CopyN(io.Discard, reader, int64(*item.Length)); err != nil {
				return errors.New("envelope item payload")
			}
			if tail, err := reader.ReadByte(); err != nil && err != io.EOF || err == nil && tail != '\n' {
				return errors.New("envelope item end")
			}
		} else if _, err = reader.ReadBytes('\n'); err != nil {
			return errors.New("envelope item payload")
		}
		items++
	}
	if items == 0 {
		return errors.New("envelope without items")
	}
	return nil
}

func allowedEnvelopeItem(kind string) bool {
	switch kind {
	case "event", "transaction", "log", "trace_metric", "client_report":
		return true
	}
	return false
}
