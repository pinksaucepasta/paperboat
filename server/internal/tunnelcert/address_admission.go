package tunnelcert

import (
	"context"
	"sync"
	"time"
)

const (
	// The budget of one zone: a call every 0.5 s (a quarter of Cloudflare's 1200 requests per 5 minutes
	// for the whole token) with room for a burst. One publish pass reserves addressStepCalls, so a slower
	// refill made every new preview wait tens of seconds behind the background reconciler.
	addressBurst         = 20
	addressRefillSeconds = 0.5
	addressStepCalls     = 4 // the zone's id once, the list, and a deletion, which looks the record up first
)

type AddressPublicationErrorKind string

const (
	AddressPublicationPending     AddressPublicationErrorKind = "pending"
	AddressPublicationConflict    AddressPublicationErrorKind = "conflict"
	AddressPublicationUnsupported AddressPublicationErrorKind = "unsupported"
)

// AddressPublicationError lets the reconciler branch without parsing provider
// text. Detail never holds the key: it is ours, or the DNS company's answer as dnsrecords.Error masks it.
type AddressPublicationError struct {
	Kind   AddressPublicationErrorKind
	Detail string
	status int
	causes []error
}

func (e *AddressPublicationError) Error() string {
	return "address publication " + string(e.Kind) + ": " + e.Detail
}

func (e *AddressPublicationError) Unwrap() []error {
	causes := make([]error, 0, len(e.causes))
	for _, cause := range e.causes {
		if cause != nil {
			causes = append(causes, cause)
		}
	}
	return causes
}

func (e *AddressPublicationError) DiagnosticStatus() int {
	if e.status >= 400 && e.status <= 599 {
		return e.status
	}
	return 0
}

func addressError(kind AddressPublicationErrorKind, detail string) error {
	return &AddressPublicationError{Kind: kind, Detail: detail}
}

func addressErrorWithCauses(kind AddressPublicationErrorKind, detail string, status int, causes ...error) error {
	return &AddressPublicationError{Kind: kind, Detail: detail, status: status, causes: causes}
}

type memoryAddressAdmission struct {
	concurrent chan struct{}
	mu         sync.Mutex
	tokens     float64
	updated    time.Time
	blocked    time.Time
}

// AddressAdmission bounds provider calls. Production uses the
// database-backed implementation so replicas share one per-zone budget.
type AddressAdmission interface {
	Acquire(context.Context) (func(), error)
	Reserve(context.Context, int) (context.Context, func(), error)
	Block(context.Context, string) error
}

func (a *memoryAddressAdmission) Acquire(ctx context.Context) (func(), error) {
	if reservation, ok := ctx.Value(addressReservationKey{}).(*addressReservation); ok && reservation.owner == a {
		return reservation.acquire(ctx)
	}
	for {
		a.mu.Lock()
		now := time.Now()
		if now.Before(a.blocked) {
			wait := time.Until(a.blocked)
			a.mu.Unlock()
			if err := waitContext(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}
		elapsed := now.Sub(a.updated).Seconds()
		a.tokens += elapsed / addressRefillSeconds
		if a.tokens > addressBurst {
			a.tokens = addressBurst
		}
		a.updated = now
		if a.tokens >= 1 {
			a.tokens--
			a.mu.Unlock()
			break
		}
		wait := time.Duration((1 - a.tokens) * addressRefillSeconds * float64(time.Second))
		a.mu.Unlock()
		if err := waitContext(ctx, wait); err != nil {
			return nil, err
		}
	}
	select {
	case a.concurrent <- struct{}{}:
		return func() { <-a.concurrent }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type addressReservationKey struct{}
type addressReservation struct {
	owner      AddressAdmission
	mu         sync.Mutex
	remaining  int
	closed     bool
	concurrent chan struct{}
	check      func(context.Context) error
	refund     func(int)
}

func (r *addressReservation) acquire(ctx context.Context) (func(), error) {
	select {
	case r.concurrent <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release := func() { <-r.concurrent }
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.remaining == 0 {
		release()
		return nil, addressError(AddressPublicationPending, "reserved provider step exhausted")
	}
	if err := r.check(ctx); err != nil {
		release()
		return nil, err
	}
	r.remaining--
	return release, nil
}
func (r *addressReservation) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	r.refund(r.remaining)
	r.remaining = 0
}
func (a *memoryAddressAdmission) Reserve(ctx context.Context, count int) (context.Context, func(), error) {
	if count < 1 || count > addressBurst {
		return nil, nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	select {
	case a.concurrent <- struct{}{}:
	default:
		return nil, nil, addressError(AddressPublicationPending, "provider concurrency unavailable")
	}
	a.mu.Lock()
	now := time.Now()
	a.tokens = min(float64(addressBurst), a.tokens+now.Sub(a.updated).Seconds()/addressRefillSeconds)
	a.updated = now
	if now.Before(a.blocked) || a.tokens < float64(count) {
		a.mu.Unlock()
		<-a.concurrent
		return nil, nil, addressError(AddressPublicationPending, "provider step budget unavailable")
	}
	a.tokens -= float64(count)
	a.mu.Unlock()
	reservation := &addressReservation{owner: a, remaining: count, concurrent: make(chan struct{}, 1)}
	reservation.check = func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if time.Now().Before(a.blocked) {
			return addressError(AddressPublicationPending, "provider retry after active")
		}
		return nil
	}
	reservation.refund = func(unused int) {
		a.mu.Lock()
		a.tokens = min(float64(addressBurst), a.tokens+float64(unused))
		a.mu.Unlock()
		<-a.concurrent
	}
	return context.WithValue(ctx, addressReservationKey{}, reservation), reservation.close, nil
}

// providerBlockDelay is how long a 429's Retry-After holds back every write to the zone. The provider's rate-limit
// window is five minutes, so a longer value never describes real throttling; honouring one blocked all preview
// DNS writes for 94 minutes, during which new previews resolved through the shared wildcard to the wrong edge.
const addressMaxBlock = 5 * time.Minute

func providerBlockDelay(retryAfter string, now time.Time) time.Duration {
	return min(parseRetryAfter(retryAfter, now), addressMaxBlock)
}

func (a *memoryAddressAdmission) Block(_ context.Context, retryAfter string) error {
	delay := providerBlockDelay(retryAfter, time.Now().UTC())
	if delay <= 0 {
		return nil
	}
	a.mu.Lock()
	until := time.Now().Add(delay)
	if until.After(a.blocked) {
		a.blocked = until
	}
	a.mu.Unlock()
	return nil
}
