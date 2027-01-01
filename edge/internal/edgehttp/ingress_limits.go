package edgehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/edgelimits"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"golang.org/x/time/rate"
)

const (
	ingressPacingChunk = 32 << 10
)

// ErrIngressDecisionInvalid reports a decision the edge cannot admit (expired, malformed).
var ErrIngressDecisionInvalid = errors.New("ingress decision invalid")

type IngressUsage interface {
	Record(environment, route string, revision uint64, ingress, egress uint64, authorityID string) error
}

// IngressLimitConfig paces one key's bytes; it never refuses a stream (edgelimits).
type IngressLimitConfig struct {
	ByteRate  rate.Limit
	ByteBurst int
}

type IngressLimits struct {
	Publication IngressLimitConfig
	Account     IngressLimitConfig
	// Throttles slows the workspaces whose fair-use bandwidth is used up; the server sends each one's rate.
	Throttles *Throttles

	maxRequestBytes atomic.Int64

	mu sync.Mutex
	// reported is set once the applied set has been logged: the first heartbeat answer is logged even when it
	// equals the defaults, so an operator can read back what this edge applies.
	reported     bool
	publications map[string]*ingressLimitState
	accounts     map[string]*ingressLimitState
}

type ingressLimitState struct {
	active   int
	bytes    *rate.Limiter
	lastUsed time.Time
}

// unlimitedIngress paces nothing: an edge enforces only the limits the server sends, and the server sends none to a
// customer-owned edge (the zero edgelimits set).
var unlimitedIngress = IngressLimitConfig{ByteRate: rate.Inf, ByteBurst: ingressPacingChunk}

// DefaultIngressLimits is what an edge applies until the first heartbeat answer carries the server's set: none.
func DefaultIngressLimits() *IngressLimits {
	return &IngressLimits{Publication: unlimitedIngress, Account: unlimitedIngress}
}

func ingressLimitConfig(l edgelimits.Limit) IngressLimitConfig {
	if l == (edgelimits.Limit{}) {
		return unlimitedIngress
	}
	return IngressLimitConfig{ByteRate: rate.Limit(l.BytesPerSecond), ByteBurst: l.ByteBurst}
}

// loggedRate is a pacing rate for the log line: 0 means unlimited.
func loggedRate(r rate.Limit) float64 {
	if r == rate.Inf {
		return 0
	}
	return float64(r)
}

// SetIngressLimits applies the server's configured set to new and current keys alike.
func (r *DataCarrierRouteRegistry) SetIngressLimits(set edgelimits.IngressLimits) error {
	if r == nil || r.ingressLimits == nil || set.Validate() != nil {
		return edgelimits.ErrInvalid
	}
	if r.ingressLimits.maxRequestBytes.Swap(set.MaxRequestBytes) != set.MaxRequestBytes {
		slog.Info("request_size_limit_applied", "max_request_bytes", set.MaxRequestBytes)
	}
	return r.ingressLimits.apply(ingressLimitConfig(set.Publication), ingressLimitConfig(set.Account))
}

// MaxRequestBytes is the largest request body the server allows on this edge; 0 is no limit (and until its first answer).
func (r *DataCarrierRouteRegistry) MaxRequestBytes() int64 {
	return r.ingressLimits.maxRequestBytes.Load()
}

func (l *IngressLimits) apply(publication, account IngressLimitConfig) error {
	if !validIngressLimit(publication) || !validIngressLimit(account) {
		return edgelimits.ErrInvalid
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.Publication == publication && l.Account == account && l.reported {
		return nil
	}
	l.reported = true
	slog.Info("ingress_limits_applied",
		"publication_bytes_per_second", loggedRate(publication.ByteRate), "publication_byte_burst", publication.ByteBurst,
		"account_bytes_per_second", loggedRate(account.ByteRate), "account_byte_burst", account.ByteBurst)
	l.Publication, l.Account = publication, account
	for _, state := range l.publications {
		state.reconfigure(publication, now)
	}
	for _, state := range l.accounts {
		state.reconfigure(account, now)
	}
	return nil
}

func (s *ingressLimitState) reconfigure(config IngressLimitConfig, now time.Time) {
	s.bytes.SetLimitAt(now, config.ByteRate)
	s.bytes.SetBurstAt(now, config.ByteBurst)
}

func newIngressLimits(config *IngressLimits) (*IngressLimits, error) {
	if config == nil {
		config = DefaultIngressLimits()
	}
	if !validIngressLimit(config.Publication) || !validIngressLimit(config.Account) {
		return nil, edgelimits.ErrInvalid
	}
	return &IngressLimits{Publication: config.Publication, Account: config.Account, Throttles: newThrottles(), publications: make(map[string]*ingressLimitState), accounts: make(map[string]*ingressLimitState)}, nil
}

func validIngressLimit(config IngressLimitConfig) bool {
	return config.ByteRate > 0 && config.ByteBurst >= ingressPacingChunk
}

type IngressLease struct {
	limits      *IngressLimits
	publication *ingressLimitState
	account     *ingressLimitState
	decision    connectorprotocol.IngressDecision
	usage       IngressUsage
	once        sync.Once
}

// AcquireIngress is called only after authority validation and before opening
// a carrier stream. The returned lease wraps application bytes after the
// ingress decision preface has been written.
func (r *DataCarrierRouteRegistry) AcquireIngress(ctx context.Context, decision connectorprotocol.IngressDecision) (*IngressLease, error) {
	if r == nil || ctx == nil || decision.Validate(time.Now().UTC()) != nil || r.ingressLimits == nil {
		return nil, ErrIngressDecisionInvalid
	}
	return r.ingressLimits.acquire(decision, r.usage), nil
}

// Throttles is the registry's throttle state, shared with the browser terminal bridge.
func (r *DataCarrierRouteRegistry) Throttles() *Throttles {
	if r == nil || r.ingressLimits == nil {
		return nil
	}
	return r.ingressLimits.Throttles
}

// SetThrottled makes the registry's ingress carry the listed workspaces' traffic at the throttled rate.
func (r *DataCarrierRouteRegistry) SetThrottled(entries []connectorprotocol.IngressThrottle) {
	if r != nil && r.ingressLimits != nil {
		r.ingressLimits.Throttles.Set(entries)
	}
}

// AcquireAdmittedIngress is only for a registered private connection after a
// current server continuation check; it cannot authorize a new private grant.
func (r *DataCarrierRouteRegistry) AcquireAdmittedIngress(ctx context.Context, d connectorprotocol.IngressDecision) (*IngressLease, error) {
	if r == nil || ctx == nil || d.ValidateAdmitted(time.Now().UTC()) != nil || !d.ExpiresAt.After(time.Now().UTC()) || r.ingressLimits == nil {
		return nil, ErrIngressDecisionInvalid
	}
	return r.ingressLimits.acquire(d, r.usage), nil
}

// acquire never refuses: it only finds the publication's and account's shared pacers.
func (l *IngressLimits) acquire(decision connectorprotocol.IngressDecision, usage IngressUsage) *IngressLease {
	now := time.Now()
	publicationKey := decision.Binding.AccountID + "\x00" + decision.Binding.PublicationID
	accountKey := decision.Binding.AccountID
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireIdle(now)
	publication := l.state(l.publications, publicationKey, l.Publication, now)
	account := l.state(l.accounts, accountKey, l.Account, now)
	publication.active++
	account.active++
	return &IngressLease{limits: l, publication: publication, account: account, decision: decision, usage: usage}
}

// state returns key's pacer; idle keys are dropped by expireIdle, so the table follows the keys in use.
func (l *IngressLimits) state(table map[string]*ingressLimitState, key string, config IngressLimitConfig, now time.Time) *ingressLimitState {
	state := table[key]
	if state == nil {
		state = &ingressLimitState{bytes: rate.NewLimiter(config.ByteRate, config.ByteBurst)}
		table[key] = state
	}
	state.lastUsed = now
	return state
}

func (l *IngressLimits) expireIdle(now time.Time) {
	for key, state := range l.publications {
		if state.active == 0 && now.Sub(state.lastUsed) >= time.Minute && state.bytes.TokensAt(now) >= float64(state.bytes.Burst()) {
			delete(l.publications, key)
		}
	}
	for key, state := range l.accounts {
		if state.active == 0 && now.Sub(state.lastUsed) >= time.Minute && state.bytes.TokensAt(now) >= float64(state.bytes.Burst()) {
			delete(l.accounts, key)
		}
	}
}

func (l *IngressLease) Wrap(ctx context.Context, stream io.ReadWriteCloser) io.ReadWriteCloser {
	lease, err := admission.Admit(ctx, time.Time{}, nil)
	if err != nil {
		_ = stream.Close()
		l.Release()
		return stream
	}
	streamCtx, cancelStream := context.WithCancel(lease.Context())
	cancel := func() { cancelStream(); lease.Close() }
	s := &meteredIngressStream{ctx: streamCtx, stream: stream, lease: l, cancel: cancel}
	context.AfterFunc(streamCtx, func() { _ = s.Close() })
	return s
}

// AllowPacket takes a UDP packet with this many payload bytes from the pacers, headers included, without waiting: a
// packet over the limit is dropped, as a full link would drop it.
func (l *IngressLease) AllowPacket(payload int) bool {
	now, bytes := time.Now(), udpflow.WireSize(payload)
	if !l.publication.bytes.AllowN(now, bytes) || !l.account.bytes.AllowN(now, bytes) {
		return false
	}
	throttle, slowed := l.limits.Throttles.pacer(l.decision.Binding.Hostname, now)
	return !slowed || throttle.allow(now, bytes)
}

func (l *IngressLease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		now := time.Now()
		l.limits.mu.Lock()
		l.publication.active--
		l.account.active--
		l.publication.lastUsed, l.account.lastUsed = now, now
		l.limits.mu.Unlock()
	})
}

type meteredIngressStream struct {
	cancel   context.CancelFunc
	ctx      context.Context
	stream   io.ReadWriteCloser
	lease    *IngressLease
	once     sync.Once
	closeErr error
}

func (s *meteredIngressStream) Read(payload []byte) (int, error)  { return s.transfer(payload, false) }
func (s *meteredIngressStream) Write(payload []byte) (int, error) { return s.transfer(payload, true) }

func (s *meteredIngressStream) transfer(payload []byte, ingress bool) (int, error) {
	total := 0
	for len(payload) > 0 {
		chunk := len(payload)
		if chunk > ingressPacingChunk {
			chunk = ingressPacingChunk
		}
		if err := s.wait(chunk); err != nil {
			return total, err
		}
		var n int
		var err error
		if ingress {
			n, err = s.stream.Write(payload[:chunk])
		} else {
			n, err = s.stream.Read(payload[:chunk])
		}
		if n > 0 {
			total += n
			if s.lease.usage != nil {
				var usageErr error
				if ingress {
					usageErr = s.lease.usage.Record(s.lease.decision.Binding.EnvironmentID, s.lease.decision.Binding.RouteID, s.lease.decision.Binding.RouteGeneration, uint64(n), 0, ingressUsageAuthority(s.lease.decision))
				} else {
					usageErr = s.lease.usage.Record(s.lease.decision.Binding.EnvironmentID, s.lease.decision.Binding.RouteID, s.lease.decision.Binding.RouteGeneration, 0, uint64(n), ingressUsageAuthority(s.lease.decision))
				}
				if usageErr != nil {
					return total, errors.Join(usageErr, err)
				}
			}
		}
		payload = payload[n:]
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrNoProgress
		}
		if !ingress {
			return total, nil
		}
	}
	return total, nil
}

func (s *meteredIngressStream) wait(bytes int) error {
	if err := s.lease.publication.bytes.WaitN(s.ctx, bytes); err != nil {
		return err
	}
	if err := s.lease.account.bytes.WaitN(s.ctx, bytes); err != nil {
		return err
	}
	return s.lease.limits.Throttles.Wait(s.ctx, s.lease.decision.Binding.Hostname, bytes)
}

func (s *meteredIngressStream) CloseWrite() error {
	if closer, ok := s.stream.(interface{ CloseWrite() error }); ok {
		return closer.CloseWrite()
	}
	return errors.New("ingress stream does not support TCP half-close")
}

func (s *meteredIngressStream) Close() error {
	s.once.Do(func() {
		s.closeErr = s.stream.Close()
		s.lease.Release()
	})
	if s.cancel != nil {
		s.cancel()
	}
	return s.closeErr
}

func ingressUsageAuthority(d connectorprotocol.IngressDecision) string {
	if d.GrantID != "" {
		return "grant:" + d.GrantID
	}
	return fmt.Sprintf("public:%s:%d", d.Binding.PublicationID, d.Binding.PublicationGeneration)
}
