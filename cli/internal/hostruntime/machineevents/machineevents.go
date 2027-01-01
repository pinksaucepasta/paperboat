// Package machineevents lets a machine learn about server-side changes to what it caches without
// polling at a short interval. One worker Hub per machine holds a single long request to the control plane
// (POST /v1/machine-events/wait). The server answers with the generation of every topic that moved
// past the generation the machine last saw, or with 204 after about 55 seconds. Generations carry no
// data: a woken subscriber refreshes through its own endpoint.
//
// While the wait loop is healthy, a subscriber's own poll becomes a slow safety net; while it is not,
// subscribers poll at their normal interval, so a failing wait loop never makes a machine slower than
// before it existed.
package machineevents

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	jitterrand "math/rand/v2"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

// Path is the control-plane endpoint a Hub waits on.
const Path = "/v1/machine-events/wait"

// Topic names one family of server-side changes.
type Topic string

const (
	TopicMachineAccess Topic = "machine_access"
	TopicPeerNetwork   Topic = "peer_network"
	TopicTunnels       Topic = "tunnels"
	TopicConfig        Topic = "config"
	TopicInventory     Topic = "inventory"
	// TopicPrivateRoutes moves when the private-access routes this machine can open change.
	TopicPrivateRoutes Topic = "private_routes"
	// TopicMachineServices moves when a machine in this machine's audience publishes a changed
	// service snapshot (ports).
	TopicMachineServices Topic = "machine_services"
	// TopicRecordingPolicy moves when the machine's team recording policy or key changed.
	TopicRecordingPolicy Topic = recording.Topic
	TopicStoredFiles     Topic = "stored_files"
	// TopicRecipe moves when what a machine paired from a recipe applies changed (GET /v1/recipe-machine), and when
	// any machine changes workspace.
	TopicRecipe Topic = "recipe"
	// TopicTeamInbox moves when a Team Inbox request arrives for this account or changes state.
	TopicTeamInbox Topic = "team_inbox"
	// TopicLANRequests moves when the server queues LAN work for this machine: a discovery, a Wake-on-LAN or a
	// common-port check of a published host (GET /v1/runtime-lan-requests).
	TopicLANRequests Topic = "lan_requests"
	// TopicPresence moves when a machine this account lists comes online or goes offline.
	TopicPresence Topic = "presence"
	// TopicEdges moves when Paperboat's edges changed: one started, came back or left. Every machine hears it.
	TopicEdges Topic = "edges"
)

const (
	// DefaultFallbackInterval is how often a subscriber still refreshes while the wait loop is healthy.
	// Every wait compares a stored generation, so no change is missed; this is only a safety net. A
	// refresh that failed is repeated with Retry, not after this.
	DefaultFallbackInterval = time.Hour
	// requestTimeout exceeds the 55 s the server holds a request (machineevents.MaxWait), with room for the round trip.
	requestTimeout = 70 * time.Second
	// WaitTimeout bounds one wait made by a caller's own client; see requestTimeout.
	WaitTimeout   = requestTimeout
	minBackoff    = time.Second
	maxBackoff    = 30 * time.Second
	responseLimit = 4 << 10
	// A break that just began is retried every few seconds: until a wait gets through, this machine hears of no
	// revocation, also when the server has long been back. One that lasts grows to maxBackoff, as does a refusal.
	breakBackoff = 4 * time.Second
	recentBreak  = 2 * time.Minute
	// Those quick retries bring every machine back within seconds of the server. What moved is heard at once; refreshing
	// the rest, which did not move, is spread over this, as the slow retries spread it.
	recoverySpread = 30 * time.Second
	// A break in the stream this short (a server restart or a rollout) wakes only the consumers whose topics moved
	// meanwhile: the first answer names every topic's stored generation, so a change made during the break is applied at
	// once, and a consumer whose own request fell into it repeats that itself. Every machine refreshing everything after
	// a restart, even spread over five minutes, was the largest load a server ever saw. After a longer break (an outage,
	// a laptop that slept) everybody refreshes at once.
	shortBreak   = 20 * time.Second
	shortSilence = 2 * time.Minute
)

// ErrInvalid reports a Hub configured without what it needs.
var ErrInvalid = errors.New("machine events configuration is invalid")

// Config wires a Hub to the control plane and the machine's identity.
type Config struct {
	ControlURL string
	Tokens     interface {
		Token(context.Context) (string, error)
	}
	Proofs interface {
		Proof(ctx context.Context, operationID, method, path string, body []byte) ([]byte, error)
	}
	OperationID func() (string, error)
	Transport   http.RoundTripper
	// FallbackInterval is the safety-net poll interval of subscribers while the loop is healthy.
	FallbackInterval time.Duration
}

// WaitFunc performs one wait request: it returns the topics whose generation is above the one given,
// or none after the server's hold time.
type WaitFunc func(ctx context.Context, known map[Topic]int64) (map[Topic]int64, error)

// Hub runs the wait loop and wakes subscribers.
type Hub struct {
	wait     WaitFunc
	fallback time.Duration

	mu            sync.Mutex
	subs          map[Topic][]*Subscription
	known         map[Topic]int64
	healthy       bool
	invalidations uint64        // wakes without a topic generation change (401 or recovery)
	heard         time.Time     // wall clock of the last answer or healthy push: it also counts the time asleep
	broke         time.Time     // when the healthy stream last failed
	lastPush      time.Time     // nonzero for locally forwarded events; health expires if the worker stops
	changed       chan struct{} // closed and replaced when a topic is first subscribed
	// recovered gets one token each time the wait loop succeeds again after failing: the control plane is
	// reachable again. One consumer: the offline audit uploader.
	recovered chan struct{}
	// turned gets one token when the wait loop fails or recovers. One consumer: the daemon event forwarder.
	turned chan struct{}
	cancel context.CancelFunc
	done   chan struct{}
}

// New builds a hub for a host that authenticates with its machine identity. The loop starts with Start.
func New(config Config) (*Hub, error) {
	parsed, err := url.Parse(config.ControlURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || config.Tokens == nil || config.Proofs == nil || config.OperationID == nil || config.Transport == nil {
		return nil, ErrInvalid
	}
	endpoint := strings.TrimRight(config.ControlURL, "/") + Path
	signed := &signedWaiter{
		endpoint: endpoint, tokens: config.Tokens, proofs: config.Proofs, operationID: config.OperationID,
		client: &http.Client{
			Transport: errorreport.TransportOperation(config.Transport, endpoint, "machine_events"), Timeout: requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("machine events redirect refused") },
		},
	}
	return NewWithWaiter(signed.wait, config.FallbackInterval)
}

// UserWaiter adapts a wait that speaks plain topic names (the CLI's API client) to a WaitFunc and
// bounds each request by WaitTimeout.
func UserWaiter(wait func(ctx context.Context, known map[string]int64) (map[string]int64, error)) WaitFunc {
	return func(ctx context.Context, known map[Topic]int64) (map[Topic]int64, error) {
		names := make(map[string]int64, len(known))
		for topic, generation := range known {
			names[string(topic)] = generation
		}
		ctx, cancel := context.WithTimeout(ctx, WaitTimeout)
		defer cancel()
		moved, err := wait(ctx, names)
		if err != nil {
			return nil, err
		}
		topics := make(map[Topic]int64, len(moved))
		for name, generation := range moved {
			topics[Topic(name)] = generation
		}
		return topics, nil
	}
}

// NewWithWaiter builds a hub around any wait request, for callers that authenticate another way
// (the signed-in CLI daemon waits with the user's credential). A zero fallback uses the default.
func NewWithWaiter(wait WaitFunc, fallback time.Duration) (*Hub, error) {
	if wait == nil || fallback < 0 {
		return nil, ErrInvalid
	}
	if fallback == 0 {
		fallback = DefaultFallbackInterval
	}
	return &Hub{wait: wait, fallback: fallback, subs: make(map[Topic][]*Subscription), known: make(map[Topic]int64), changed: make(chan struct{}), recovered: make(chan struct{}, 1), turned: make(chan struct{}, 1)}, nil
}

// Subscribe registers interest in one or more topics; the subscription wakes when any of them moves.
// Subscribe before Start, or at any time; a topic that is already known to have changed wakes the new
// subscriber once, so it refreshes right away.
func (h *Hub) Subscribe(topics ...Topic) *Subscription {
	if h == nil {
		return nil
	}
	sub := &Subscription{hub: h, wake: make(chan struct{}, 1)}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, topic := range topics {
		if _, subscribed := h.known[topic]; !subscribed {
			h.known[topic] = 0
			close(h.changed)
			h.changed = make(chan struct{})
		}
		h.subs[topic] = append(h.subs[topic], sub)
	}
	return sub
}

// Generation is the last one heard for topic, 0 before the first answer. It moves before the topic's subscribers wake.
func (h *Hub) Generation(topic Topic) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.known[topic]
}

// Healthy reports whether the last wait request succeeded.
func (h *Hub) Healthy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.healthy && (h.lastPush.IsZero() || time.Since(h.lastPush) < PushHealthLifetime)
}

// Start runs the wait loop until Shutdown or ctx ends.
func (h *Hub) Start(ctx context.Context) error {
	if h == nil || ctx == nil || h.wait == nil {
		return ErrInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done != nil {
		return errors.New("machine events already started")
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	h.cancel, h.done = cancel, done
	// The loop closes its own channel: Shutdown clears h.done, possibly before this goroutine runs.
	go func() { defer safego.Report(); defer close(done); h.run(runCtx) }()
	return nil
}

// Shutdown stops the loop and waits for it.
func (h *Hub) Shutdown(ctx context.Context) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	cancel, done := h.cancel, h.done
	h.cancel, h.done = nil, nil
	h.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Hub) run(ctx context.Context) {
	backoff := time.Duration(0)
	failing, quick, broke := false, false, time.Time{}
	var spread *time.Timer // wakes everybody after a break that was retried quickly
	defer func() {
		if spread != nil {
			spread.Stop()
		}
	}()
	streak := errorreport.Streak{Component: "paperboat-daemon", Operation: "machine_events", Code: "control_request_failed"}
	for ctx.Err() == nil {
		topics, changed := h.snapshot()
		if len(topics) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
			continue
		}
		if failing {
			// Nothing known: the server answers at once instead of holding the first wait that gets through, up to 55 s.
			for topic := range topics {
				topics[topic] = 0
			}
		}
		moved, err := h.wait(ctx, topics)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			h.setHealthy(false)
			// A refused wait (401) is this machine being revoked or signed out: every consumer refreshes now
			// and learns it, instead of on its next periodic check seconds later.
			status := errorreport.ProjectFault(ctx, "paperboat-daemon", "machine_events", "delivery", "control_request_failed", err).HTTPStatus
			if status == http.StatusUnauthorized {
				h.wakeAll()
			}
			first := !failing
			if first {
				broke = time.Now()
			}
			failing = true
			// Revocations and inventory changes stop arriving while waits fail: once per failure streak.
			streak.Fail(ctx, "delivery", err)
			most := maxBackoff
			if quick = (status == 0 || status >= http.StatusInternalServerError) && time.Since(broke) < recentBreak; quick {
				most = breakBackoff
			}
			backoff = min(max(backoff*2, minBackoff), most)
			timer := time.NewTimer(retryDelay(backoff, first))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			continue
		}
		recoveredNow := failing
		failing, backoff = false, 0
		streak.Succeed(ctx)
		short := h.shortBreak()
		h.deliver(moved) // first, so that nobody trusts what it holds between the recovery and the news
		h.setHealthy(true)
		if !recoveredNow {
			continue
		}
		select {
		case h.recovered <- struct{}{}:
		default:
		}
		switch {
		case short:
		case quick && time.Since(broke) >= shortBreak:
			if spread != nil {
				spread.Stop()
			}
			spread = time.AfterFunc(time.Duration(jitterrand.Int64N(int64(recoverySpread))), func() {
				if ctx.Err() == nil {
					h.wakeAll()
				}
			})
		default:
			h.wakeAll()
		}
	}
}

// reconnectSpread is the window a first retry is spread over: a server rollout ends every held wait at
// once, and without jitter all daemons would come back together.
const reconnectSpread = 5 * time.Second

// retryDelay is how long the wait loop sleeps after a failed wait: the first failure after a healthy stream is
// spread uniformly over [minBackoff, minBackoff+reconnectSpread), later ones are backoff plus up to half again.
func retryDelay(backoff time.Duration, first bool) time.Duration {
	if first {
		return minBackoff + time.Duration(jitterrand.Int64N(int64(reconnectSpread)))
	}
	return backoff + time.Duration(jitterrand.Int64N(int64(backoff/2)+1))
}

func (h *Hub) snapshot() (map[Topic]int64, <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	topics := make(map[Topic]int64, len(h.known))
	for topic, generation := range h.known {
		topics[topic] = generation
	}
	return topics, h.changed
}

func (h *Hub) wakeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invalidations++
	for _, subs := range h.subs {
		for _, sub := range subs {
			sub.notify()
		}
	}
}

// shortBreak reports whether the stream that is back was only briefly gone.
func (h *Hub) shortBreak() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.shortBreakLocked()
}

func (h *Hub) shortBreakLocked() bool {
	return !h.heard.IsZero() && time.Now().Round(0).Sub(h.heard) < shortSilence && time.Since(h.broke) < shortBreak
}

func (h *Hub) setHealthyLocked(value bool) (turned bool) {
	turned = h.healthy != value
	h.healthy = value
	if value {
		h.heard = time.Now().Round(0)
	}
	if turned && !value {
		h.broke = time.Now()
	}
	return turned
}

func (h *Hub) setHealthy(value bool) {
	h.mu.Lock()
	turned := h.setHealthyLocked(value)
	h.mu.Unlock()
	if turned {
		select {
		case h.turned <- struct{}{}:
		default:
		}
	}
}

// deliver records the new generations and wakes the topics' subscribers.
func (h *Hub) deliver(moved map[Topic]int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for topic, generation := range moved {
		if generation <= h.known[topic] {
			continue
		}
		h.known[topic] = generation
		for _, sub := range h.subs[topic] {
			sub.notify()
		}
	}
}

// signedWaiter is the machine-identity wait request.
type signedWaiter struct {
	endpoint string
	tokens   interface {
		Token(context.Context) (string, error)
	}
	proofs interface {
		Proof(ctx context.Context, operationID, method, path string, body []byte) ([]byte, error)
	}
	operationID func() (string, error)
	client      *http.Client
}

func (w *signedWaiter) wait(ctx context.Context, topics map[Topic]int64) (map[Topic]int64, error) {
	operationID, err := w.operationID()
	if err != nil || operationID == "" {
		return nil, fmt.Errorf("machine events operation id: %w", errors.Join(ErrInvalid, err))
	}
	body, err := json.Marshal(struct {
		Topics map[Topic]int64 `json:"topics"`
	}{topics})
	if err != nil {
		return nil, err
	}
	token, err := w.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("machine events identity: %w", err)
	}
	proof, err := w.proofs.Proof(ctx, operationID, http.MethodPost, Path, body)
	if err != nil {
		return nil, fmt.Errorf("machine events proof: %w", err)
	}
	request, err := http.NewRequestWithContext(httptransport.LongPoll(ctx), http.MethodPost, w.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("X-Paperboat-Machine-Identity", token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Idempotency-Key", operationID)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := w.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusNoContent:
		return nil, nil
	case http.StatusOK:
		var answer struct {
			Topics map[Topic]int64 `json:"topics"`
		}
		if err := json.NewDecoder(io.LimitReader(response.Body, responseLimit)).Decode(&answer); err != nil {
			return nil, fmt.Errorf("machine events response: %w", err)
		}
		return answer.Topics, nil
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, responseLimit))
		return nil, errorreport.HTTPStatusFailure(response)
	}
}

// Subscription is one consumer's view of a topic. A nil Subscription is valid and means the consumer
// polls at its own interval.
type Subscription struct {
	hub  *Hub
	wake chan struct{}
}

func (s *Subscription) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Wait blocks until the consumer should refresh and reports false when ctx ended first. It returns
// at once when the topic changed, after base when the wait loop is unhealthy, and after the hub's
// fallback interval otherwise.
func (s *Subscription) Wait(ctx context.Context, base time.Duration) bool {
	if s == nil {
		timer := time.NewTimer(base)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}
	started, fallback := time.Now(), backoff.Spread(s.hub.fallback)
	timer := time.NewTimer(min(base, fallback))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-s.wake:
			return true
		case <-timer.C:
			if !s.hub.Healthy() || time.Since(started) >= fallback {
				return true
			}
			timer.Reset(min(base, fallback-time.Since(started)))
		}
	}
}

// Retry is Wait for a consumer whose last refresh failed: it returns when the topic changed, or after the given time however
// healthy the wait loop is. It reports false when ctx ended first.
func (s *Subscription) Retry(ctx context.Context, after time.Duration) bool {
	timer := time.NewTimer(after)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-s.Changed():
		return true
	case <-timer.C:
		return true
	}
}

// Recovered gets a token when the wait loop succeeds again after failing (the control plane is reachable again); nil
// for a nil Hub. Meant for one consumer.
func (h *Hub) Recovered() <-chan struct{} {
	if h == nil {
		return nil
	}
	return h.recovered
}

// Turned gets a token when the wait loop fails (changes are not heard until it recovers) and when it recovers: read
// Healthy for which. Meant for one consumer.
func (h *Hub) Turned() <-chan struct{} { return h.turned }

// Healthy reports whether the hub's wait loop is currently receiving changes; a nil Subscription never is.
func (s *Subscription) Healthy() bool {
	return s != nil && s.hub.Healthy()
}

// Recovered is the hub's.
func (s *Subscription) Recovered() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.hub.Recovered()
}

// Changed exposes wake-ups for consumers that already have their own loop and timer.
func (s *Subscription) Changed() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.wake
}
