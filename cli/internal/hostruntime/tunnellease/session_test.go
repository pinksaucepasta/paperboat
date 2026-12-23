package tunnellease

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

type sessionReaderFunc func([]byte) (int, error)

func (f sessionReaderFunc) Read(value []byte) (int, error) { return f(value) }

type sessionTemporaryError struct{}

func (sessionTemporaryError) Error() string   { return "temporary lease transport failure" }
func (sessionTemporaryError) Timeout() bool   { return true }
func (sessionTemporaryError) Temporary() bool { return true }

var _ net.Error = sessionTemporaryError{}

type sessionLeaseClient struct {
	mu          sync.Mutex
	created     []LeaseRequest
	renewed     []Lease
	renewKeys   []string
	stopLeases  []Lease
	stopKeys    []string
	renewErr    error
	renewErrs   []error       // returned one per renew, before renewErr
	renewExtend time.Duration // a successful renew moves LeaseDeadline this far forward
	stopErr     error
	stopDone    chan struct{}
}

type sessionRenewObservationClient struct {
	*sessionLeaseClient
	called chan Lease
}

func (c *sessionRenewObservationClient) Renew(ctx context.Context, lease Lease, idempotencyKey string) (Lease, error) {
	c.called <- lease
	return c.sessionLeaseClient.Renew(ctx, lease, idempotencyKey)
}

func (c *sessionLeaseClient) Create(_ context.Context, request LeaseRequest) (Lease, error) {
	c.mu.Lock()
	c.created = append(c.created, request)
	c.mu.Unlock()
	return sessionTestLease(request), nil
}

func (c *sessionLeaseClient) Renew(_ context.Context, lease Lease, idempotencyKey string) (Lease, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.renewKeys = append(c.renewKeys, idempotencyKey)
	if len(c.renewErrs) > 0 {
		err := c.renewErrs[0]
		c.renewErrs = c.renewErrs[1:]
		return Lease{}, err
	}
	if c.renewErr != nil {
		return Lease{}, c.renewErr
	}
	renewed := lease
	generation := lease.Generation
	if generation < 1 {
		generation = leaseGenerationForID(lease.ID, lease.ETag)
	}
	renewed.ETag = formatLeaseETag(lease.ID, generation+1)
	renewed.LastRenewedAt = time.Now().UTC()
	renewed.LeaseDeadline = lease.LeaseDeadline.Add(c.renewExtend)
	// A server lease never outlives its user deadline; validateSessionLease rejects one that does.
	if renewed.UserDeadline != nil && renewed.LeaseDeadline.After(*renewed.UserDeadline) {
		renewed.LeaseDeadline = *renewed.UserDeadline
	}
	c.renewed = append(c.renewed, renewed)
	return renewed, nil
}

func (c *sessionLeaseClient) Stop(_ context.Context, lease Lease, idempotencyKey string) error {
	c.mu.Lock()
	c.stopLeases = append(c.stopLeases, lease)
	c.stopKeys = append(c.stopKeys, idempotencyKey)
	if c.stopDone != nil {
		select {
		case <-c.stopDone:
		default:
			close(c.stopDone)
		}
	}
	err := c.stopErr
	c.mu.Unlock()
	return err
}

type sessionCarrier struct {
	mu       sync.Mutex
	runs     int
	runLease []Lease
	closed   chan struct{}
	run      func(context.Context, Lease, func(Lease) error) error
}

func (c *sessionCarrier) Run(ctx context.Context, lease Lease, ready func(Lease) error) error {
	c.mu.Lock()
	c.runs++
	c.runLease = append(c.runLease, lease)
	run := c.run
	c.mu.Unlock()
	if run == nil {
		// A test that never gives the carrier a run still starts the session's carrier goroutine.
		<-ctx.Done()
		return ctx.Err()
	}
	return run(ctx, lease, ready)
}

func (c *sessionCarrier) Close(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed != nil {
		select {
		case <-c.closed:
		default:
			close(c.closed)
		}
	}
	return nil
}

func sessionTestLease(request LeaseRequest) Lease {
	now := time.Now().UTC()
	deadline := now.Add(time.Hour)
	var userDeadline *time.Time
	if request.UserDeadline != nil {
		deadline = request.UserDeadline.UTC()
		userDeadline = &deadline
	}
	return Lease{
		ID: "prv_session_1", AccountID: "acct_1", ActorID: "actor_1",
		OwnerMachineID: request.OwnerMachineID, OwnerSessionID: request.OwnerSessionID, OwnerSessionKind: request.OwnerSessionKind, Target: request.Target,
		AccessMode: cmp.Or(request.AccessMode, "public"), Endpoint: "https://quiet-river-7.tunnel.example.test", EndpointState: "ready", ETag: formatLeaseETag("prv_session_1", 1),
		LeaseDeadline: deadline, UserDeadline: userDeadline, State: "connecting", AllocationState: "pending", EdgeState: "pending", OriginState: "unknown",
		CreatedAt: now, LastRenewedAt: now,
	}
}

func sessionReadyLease(lease Lease) Lease {
	lease.State = "ready"
	lease.AllocationState = "ready"
	lease.EdgeState = "ready"
	lease.OriginState = "ready"
	return lease
}

func newSessionTest(t *testing.T, carrierRun func(context.Context, Lease, func(Lease) error) error) (*Session, *sessionLeaseClient, *sessionCarrier) {
	t.Helper()
	client := &sessionLeaseClient{}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: carrierRun}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target:        LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		RenewInterval: time.Hour, ShutdownTimeout: time.Second, ReconnectBackoff: time.Millisecond,
		MaxReconnectBackoff: 2 * time.Millisecond, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return session, client, carrier
}

func TestSessionPublishesOnlyAfterFullReadiness(t *testing.T) {
	started := make(chan struct{})
	allowReady := make(chan struct{})
	session, client, carrier := newSessionTest(t, func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		close(started)
		<-allowReady
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	})
	defer session.Stop(context.Background())
	<-started
	if url, ok := session.URL(); ok || url != "" {
		t.Fatalf("URL before readiness = %q, %v", url, ok)
	}
	close(allowReady)
	ready, err := session.WaitReady(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ready.Endpoint != "https://quiet-river-7.tunnel.example.test" {
		t.Fatalf("endpoint = %q", ready.Endpoint)
	}
	if url, ok := session.URL(); !ok || url != ready.Endpoint {
		t.Fatalf("URL after readiness = %q, %v", url, ok)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.created) != 1 || client.created[0].AccessMode != "" {
		t.Fatalf("create requests = %#v", client.created)
	}
	if len(carrier.runLease) != 1 || carrier.runLease[0].Endpoint != ready.Endpoint {
		t.Fatalf("carrier leases = %#v", carrier.runLease)
	}
}

func TestSessionWaitPreservesOperationalFailureJoinedWithCancellation(t *testing.T) {
	session, _, _ := newSessionTest(t, func(context.Context, Lease, func(Lease) error) error {
		return errors.Join(context.Canceled, io.ErrUnexpectedEOF)
	})

	err := session.Wait()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("wait error lost cancellation: %v", err)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("wait error lost original carrier failure: %v", err)
	}
}

func TestSessionWaitPreservesParentCancellationCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(context.Canceled)
	started := make(chan struct{})
	client := &sessionLeaseClient{}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, _ Lease, _ func(Lease) error) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}
	session, err := Start(ctx, SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target:        LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		RenewInterval: time.Hour, ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	cancel(io.ErrUnexpectedEOF)
	err = session.Wait()
	if !errors.Is(err, context.Canceled) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("wait error did not preserve cancellation and parent cause: %v", err)
	}
}

func TestSessionEndpointProjectionCanBecomeReadyAndStaleWithoutChangingIdentity(t *testing.T) {
	session, _, _ := newSessionTest(t, func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := session.Stop(ctx); err != nil {
			t.Errorf("stop session: %v", err)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := session.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	initial := session.currentLease()
	custom := initial
	custom.Endpoint = "https://app.customer.example"
	custom.EndpointState = "ready"
	custom.Generation = 2
	custom.ETag = formatLeaseETag(custom.ID, custom.Generation)
	custom.LastRenewedAt = time.Now().UTC()
	if err := session.acceptRenewal(custom, initial); err != nil {
		t.Fatalf("accept customer endpoint: %v", err)
	}
	if endpoint, ok := session.URL(); !ok || endpoint != custom.Endpoint {
		t.Fatalf("URL after custom domain became ready = %q, ready=%v", endpoint, ok)
	}

	stale := custom
	stale.Endpoint = ""
	stale.EndpointState = "custom_domain_not_ready"
	stale.State = "connecting"
	stale.AllocationState = "pending"
	stale.Generation = 3
	stale.ETag = formatLeaseETag(stale.ID, stale.Generation)
	stale.LastRenewedAt = time.Now().UTC()
	if err := session.acceptRenewal(stale, custom); err != nil {
		t.Fatalf("accept stale custom endpoint: %v", err)
	}
	if endpoint, ok := session.URL(); ok || endpoint != "" {
		t.Fatalf("URL after domain became stale = %q, ready=%v; want no URL", endpoint, ok)
	}

	recovered := sessionReadyLease(stale)
	recovered.Endpoint = "https://app.customer.example"
	recovered.EndpointState = "ready"
	recovered.Generation = 4
	recovered.ETag = formatLeaseETag(recovered.ID, recovered.Generation)
	recovered.LastRenewedAt = time.Now().UTC()
	if err := session.markReady(recovered); err != nil {
		t.Fatalf("accept recovered endpoint: %v", err)
	}
	if endpoint, ok := session.URL(); !ok || endpoint != recovered.Endpoint {
		t.Fatalf("URL after domain recovered = %q, ready=%v", endpoint, ok)
	}
}

func TestSessionRetriesCarrierReconnectWithoutChangingURL(t *testing.T) {
	var attempts int
	first := make(chan struct{})
	session, client, carrier := newSessionTest(t, func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		attempts++
		if attempts == 1 {
			close(first)
			return &RetryableCarrierError{Err: errors.New("edge disconnected")}
		}
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	})
	<-first
	ready, err := session.WaitReady(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := session.URL(); !ok || got != ready.Endpoint {
		t.Fatalf("reconnected URL = %q, %v", got, ok)
	}
	if err := session.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	carrier.mu.Lock()
	if carrier.runs != 2 || carrier.runLease[0].ID != carrier.runLease[1].ID || carrier.runLease[0].Endpoint != carrier.runLease[1].Endpoint {
		t.Fatalf("carrier reconnect leases = %#v", carrier.runLease)
	}
	carrier.mu.Unlock()
	client.mu.Lock()
	if len(client.stopLeases) != 1 {
		t.Fatalf("stop calls = %d", len(client.stopLeases))
	}
	client.mu.Unlock()
}

func TestSessionOwnerLossStopsCarrierAndRevokesLease(t *testing.T) {
	ownerDone := make(chan struct{})
	client := &sessionLeaseClient{}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, OwnerDone: ownerDone,
		RenewInterval: time.Hour, ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.WaitReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(ownerDone)
	if err := session.Wait(); err != nil {
		t.Fatal(err)
	}
	carrier.mu.Lock()
	select {
	case <-carrier.closed:
	default:
		t.Fatal("carrier was not closed")
	}
	carrier.mu.Unlock()
	client.mu.Lock()
	if len(client.stopLeases) != 1 || client.stopLeases[0].ID != "prv_session_1" {
		t.Fatalf("stop calls = %#v", client.stopLeases)
	}
	client.mu.Unlock()
}

func TestSessionRenewalLossStopsTheCarrier(t *testing.T) {
	client := &sessionLeaseClient{renewErr: errors.New("session expired")}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target:        LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		RenewInterval: time.Millisecond, ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Renewal fails every millisecond, so the loss can land before the ready lease is observed.
	if _, err := session.WaitReady(context.Background()); err != nil && !errors.Is(err, ErrLeaseLost) {
		t.Fatal(err)
	}
	err = session.Wait()
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("wait error = %v", err)
	}
	carrier.mu.Lock()
	select {
	case <-carrier.closed:
	default:
		t.Fatal("carrier was not closed after lease loss")
	}
	carrier.mu.Unlock()
}

func TestSessionDurationBecomesMaximumUserDeadline(t *testing.T) {
	client := &sessionLeaseClient{}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, Duration: time.Minute,
		RenewInterval: time.Hour, ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	if len(client.created) != 1 || client.created[0].UserDeadline == nil || time.Until(*client.created[0].UserDeadline) <= 0 {
		t.Fatalf("create deadline = %#v", client.created)
	}
	client.mu.Unlock()
	if err := session.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// startJumpedClockSession starts a ready session on a clock that the test can move forward, as a sleep does.
func startJumpedClockSession(t *testing.T, client *sessionLeaseClient, userDeadline *time.Time) (*Session, *atomic.Int64) {
	t.Helper()
	var jump atomic.Int64
	base := time.Now().UTC()
	now := func() time.Time { return base.Add(time.Duration(jump.Load())) }
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, Now: now, UserDeadline: userDeadline,
		RenewInterval: 20 * time.Millisecond, ReconnectBackoff: 5 * time.Millisecond, MaxReconnectBackoff: 5 * time.Millisecond,
		ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return session, &jump
}

// A sleep moves the wall clock past LeaseDeadline before the first renew after the wake reaches the server: a
// foreground session keeps retrying through failed renews and lives on once one succeeds.
func TestForegroundSessionSurvivesAClockJumpPastItsLeaseDeadline(t *testing.T) {
	client := &sessionLeaseClient{renewExtend: 3 * time.Hour, renewErrs: []error{sessionTemporaryError{}, sessionTemporaryError{}}}
	session, jump := startJumpedClockSession(t, client, nil)
	jump.Store(int64(2 * time.Hour))
	deadline := time.Now().Add(5 * time.Second)
	for {
		client.mu.Lock()
		renewed := len(client.renewed)
		client.mu.Unlock()
		if renewed > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the foreground session never renewed after the clock jump")
		}
		time.Sleep(5 * time.Millisecond)
	}
	client.mu.Lock()
	if len(client.renewKeys) < 3 {
		t.Fatalf("renew attempts = %d, want the two failures retried before the success", len(client.renewKeys))
	}
	client.mu.Unlock()
	if err := session.Stop(context.Background()); err != nil {
		t.Fatalf("the session ended instead of surviving the clock jump: %v", err)
	}
}

// A session with a user deadline still ends at it.
func TestSessionWithUserDeadlineStillExpiresOnAClockJump(t *testing.T) {
	deadline := time.Now().UTC().Add(time.Hour)
	session, jump := startJumpedClockSession(t, &sessionLeaseClient{renewExtend: 3 * time.Hour}, &deadline)
	// Ready first, so the jump is noticed by the renew loop and not raced by the carrier's ready callback.
	if _, err := session.WaitReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	jump.Store(int64(2 * time.Hour))
	if err := session.Wait(); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("user-deadline expiry error = %v, want ErrLeaseExpired", err)
	}
}

// The user deadline passes between create and readiness: the expiry is reported as one, and no stop is sent
// because the server owns expiration.
func TestSessionReadyAfterTheUserDeadlineReportsExpiry(t *testing.T) {
	var jump atomic.Int64
	jumped := make(chan struct{})
	client := &sessionLeaseClient{}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		<-jumped
		return ready(sessionReadyLease(lease))
	}}
	base := time.Now().UTC()
	deadline := base.Add(time.Hour)
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, UserDeadline: &deadline,
		Now:           func() time.Time { return base.Add(time.Duration(jump.Load())) },
		RenewInterval: time.Hour, ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	jump.Store(int64(2 * time.Hour))
	close(jumped)
	if err := session.Wait(); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("late readiness error = %v, want ErrLeaseExpired", err)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.stopLeases) != 0 {
		t.Fatalf("stop requests = %d, want none for an expired lease", len(client.stopLeases))
	}
}

type jumpOnRenewClient struct {
	*sessionLeaseClient
	jump *atomic.Int64
}

func (c jumpOnRenewClient) Renew(ctx context.Context, lease Lease, idempotencyKey string) (Lease, error) {
	c.jump.Store(int64(2 * time.Hour))
	return c.sessionLeaseClient.Renew(ctx, lease, idempotencyKey)
}

// The user deadline passes while a renewal is in flight: the late answer is an expiry, not a lost lease.
func TestSessionRenewAnsweredAfterTheUserDeadlineReportsExpiry(t *testing.T) {
	var jump atomic.Int64
	client := jumpOnRenewClient{sessionLeaseClient: &sessionLeaseClient{}, jump: &jump}
	carrier := &sessionCarrier{closed: make(chan struct{})}
	base := time.Now().UTC()
	deadline := base.Add(time.Hour)
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, UserDeadline: &deadline,
		Now:           func() time.Time { return base.Add(time.Duration(jump.Load())) },
		RenewInterval: 20 * time.Millisecond, ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = session.Wait()
	if !errors.Is(err, ErrLeaseExpired) || errors.Is(err, ErrLeaseLost) {
		t.Fatalf("late renewal error = %v, want only ErrLeaseExpired", err)
	}
}

func TestSessionIdempotencyKeyUsesInjectedRandomSource(t *testing.T) {
	var next byte
	reader := sessionReaderFunc(func(value []byte) (int, error) {
		for index := range value {
			value[index] = next
			next++
		}
		return len(value), nil
	})
	first, err := newSessionIdempotencyKey(reader)
	if err != nil {
		t.Fatal(err)
	}
	second, err := newSessionIdempotencyKey(reader)
	if err != nil {
		t.Fatal(err)
	}
	if first == second || len(first) < len("tunnel_")+1 || len(second) < len("tunnel_")+1 {
		t.Fatalf("keys are not unique: %q %q", first, second)
	}

	client := &sessionLeaseClient{}
	carrier := &sessionCarrier{run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	_, err = Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, Random: sessionReaderFunc(func([]byte) (int, error) {
			return 0, io.ErrUnexpectedEOF
		}),
	})
	if !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("random source failure = %v", err)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("random source failure lost its cause: %v", err)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.created) != 0 {
		t.Fatalf("create called after key failure: %d", len(client.created))
	}

	client = &sessionLeaseClient{}
	_, err = Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, IdempotencyKey: "same-key", StopIdempotencyKey: "same-key",
	})
	if !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("duplicate mutation keys error = %v", err)
	}
}

func TestSessionParentDeathStopsAndRevokes(t *testing.T) {
	var parent atomic.Int32
	parent.Store(100)
	client := &sessionLeaseClient{}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, ParentPID: func() int { return int(parent.Load()) },
		ParentPollInterval: time.Millisecond, RenewInterval: time.Hour, ShutdownTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.WaitReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	parent.Store(101)
	if err := session.Wait(); err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	if len(client.stopLeases) != 1 {
		t.Fatalf("stop calls = %d", len(client.stopLeases))
	}
	client.mu.Unlock()
}

func TestSessionExpiryLeavesLeaseForServerAfterRenewalRetriesReachDeadline(t *testing.T) {
	client := &sessionLeaseClient{renewErr: sessionTemporaryError{}}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	// Several renewals fit before the deadline even when the host is slow to schedule the first one.
	deadline := time.Now().UTC().Add(600 * time.Millisecond)
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, UserDeadline: &deadline,
		RenewInterval: 30 * time.Millisecond, ReconnectBackoff: 10 * time.Millisecond, MaxReconnectBackoff: 10 * time.Millisecond,
		ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = session.Wait()
	if !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("expiry wait error = %v", err)
	}
	client.mu.Lock()
	if len(client.stopLeases) != 0 {
		t.Fatalf("stop calls = %d, want server-owned expiry", len(client.stopLeases))
	}
	if len(client.renewKeys) < 3 || client.renewKeys[0] == "" {
		t.Fatalf("renew retry keys = %#v", client.renewKeys)
	}
	for _, key := range client.renewKeys[1 : len(client.renewKeys)-1] { // the last one asks at the deadline whether it is permanent now
		if key != client.renewKeys[0] {
			t.Fatalf("renew retry changed idempotency key: %#v", client.renewKeys)
		}
	}
	client.mu.Unlock()
	if err := session.Stop(context.Background()); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("idempotent stop error = %v", err)
	}
	client.mu.Lock()
	if len(client.stopKeys) != 0 {
		t.Fatal("stopping an expired session issued a server stop")
	}
	client.mu.Unlock()
}

func TestSessionRenewalUsesLeaseAdvancedDuringRenewalWait(t *testing.T) {
	base := time.Now().UTC()
	captured := make(chan struct{})
	release := make(chan struct{})
	var nowCalls atomic.Int32
	now := func() time.Time {
		if nowCalls.Add(1) == 2 {
			close(captured)
			<-release
		}
		return base
	}

	baseClient := &sessionLeaseClient{}
	renewCalled := make(chan Lease, 1)
	client := &sessionRenewObservationClient{sessionLeaseClient: baseClient, called: renewCalled}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, _ Lease, _ func(Lease) error) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		Now:    now, RenewInterval: time.Millisecond, ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Stop(context.Background())

	<-captured
	session.mu.Lock()
	session.lease.CreateOperationID = "operation_renew_ready"
	session.mu.Unlock()
	ready := session.currentLease()
	ready = sessionReadyLease(ready)
	ready.ETag = formatLeaseETag(ready.ID, 2)
	ready.CreateOperationID = "" // readiness projections omit the create operation
	if err := session.markReady(ready); err != nil {
		t.Fatal(err)
	}
	if got := session.currentLease().CreateOperationID; got != "operation_renew_ready" {
		t.Fatalf("readiness lost create operation: %q", got)
	}
	close(release)

	select {
	case renewedWith := <-renewCalled:
		if renewedWith.Generation != 2 || renewedWith.ETag != formatLeaseETag(ready.ID, 2) {
			t.Fatalf("renew used stale lease = %+v", renewedWith)
		}
	case <-time.After(time.Second):
		t.Fatal("renewal did not start")
	}
	if _, err := session.WaitReady(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestObservedSessionDelegatesRenewAndStopToStableRuntime(t *testing.T) {
	client := &sessionLeaseClient{}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		lease = sessionReadyLease(lease)
		lease.ETag = formatLeaseETag(lease.ID, 2)
		if err := ready(lease); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, LeaseLifecycle: LeaseLifecycleObserved,
		RenewInterval: time.Millisecond, ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.WaitReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := session.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if len(client.renewed) != 0 || len(client.stopLeases) != 0 {
		t.Fatalf("observer mutated server lease: renew=%d stop=%d", len(client.renewed), len(client.stopLeases))
	}
}

// A terminal lease says endpoint_state "ended" with no endpoint: the daemon accepts it as a valid lease and a
// renewal that returns it ends the session (ErrLeaseLost); "ended" with a live state is refused.
func TestSessionAcceptsEndedLeaseAsTerminal(t *testing.T) {
	session, _, _ := newSessionTest(t, nil)
	defer session.Stop(context.Background())
	session.mu.Lock()
	current := session.lease
	session.mu.Unlock()
	ended := current
	ended.Endpoint, ended.EndpointState, ended.State = "", "ended", "stopped"
	if err := validateSessionLease(ended, session.config, time.Now()); err != nil {
		t.Fatalf("ended stopped lease refused: %v", err)
	}
	ended.Generation = current.Generation + 1
	ended.ETag = formatLeaseETag(ended.ID, ended.Generation)
	if err := session.acceptRenewal(ended, current); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("renewal to an ended lease: %v, want ErrLeaseLost", err)
	}
	ended.State = "ready"
	if err := validateSessionLease(ended, session.config, time.Now()); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("ended ready lease accepted: %v", err)
	}
}

func TestRenewalRetriesNetworkFailuresThatAreNotTimeouts(t *testing.T) {
	// a PC just woken from sleep: the dial or DNS lookup fails at once (X-26: the tunnel lease was lost after hibernation)
	for name, err := range map[string]error{
		"unreachable": &url.Error{Op: "Post", URL: "https://api.example.test", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("network is unreachable")}},
		"dns":         &net.DNSError{Err: "no such host", Name: "api.example.test", IsNotFound: true},
	} {
		if !retryableLeaseError(err) {
			t.Fatalf("%s: a network failure during renewal was treated as lease loss", name)
		}
	}
	if retryableLeaseError(errors.New("lease is terminal")) {
		t.Fatal("a non-network renewal failure was retried")
	}
}

// X-26: a host just back from sleep is refused (401 expired credential, 403 presence, 412 generation) for a few
// seconds; the lease survives it.
func TestRenewalSurvivesOwnerRefusalsUntilThePresenceReturns(t *testing.T) {
	client := &sessionLeaseClient{renewErrs: []error{&api.APIError{Status: http.StatusUnauthorized},
		&api.APIError{Status: http.StatusForbidden}, &api.APIError{Status: http.StatusPreconditionFailed}}}
	session := startRenewalSession(t, client)
	defer session.Stop(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- session.Wait() }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		client.mu.Lock()
		done, keys := len(client.renewed) > 0, append([]string(nil), client.renewKeys...)
		client.mu.Unlock()
		if done {
			if len(keys) < 3 || keys[0] == keys[1] || keys[1] == keys[2] {
				t.Fatalf("a refused renewal was replayed with the same idempotency key: %v", keys)
			}
			return
		}
		select {
		case err := <-errc:
			t.Fatalf("lease lost on a refusal that clears: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("no renewal succeeded after the refusals")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRenewalGivesUpOnARefusalThatNeverClears(t *testing.T) {
	old := ownerRefusalWindow
	ownerRefusalWindow = 100 * time.Millisecond
	defer func() { ownerRefusalWindow = old }()
	client := &sessionLeaseClient{renewErr: &api.APIError{Status: http.StatusForbidden}}
	session := startRenewalSession(t, client)
	defer session.Stop(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- session.Wait() }()
	select {
	case err := <-errc:
		if !errors.Is(err, ErrLeaseLost) {
			t.Fatalf("error = %v, want ErrLeaseLost", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a refusal that never clears was retried forever")
	}
}

func startRenewalSession(t *testing.T, client *sessionLeaseClient) *Session {
	t.Helper()
	carrier := &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
		if err := ready(sessionReadyLease(lease)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target:        LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		RenewInterval: 20 * time.Millisecond, ReconnectBackoff: 10 * time.Millisecond, MaxReconnectBackoff: 10 * time.Millisecond,
		ShutdownTimeout: time.Second, DisableParentWatch: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// A temporary tunnel made permanent loses its time limit and keeps serving until its tunnel took over; no other lease may drop
// the limit its command asked for.
func TestSessionKeepsServingALeaseMadePermanent(t *testing.T) {
	session, _, _ := newSessionTest(t, nil)
	defer session.Stop(context.Background())
	session.mu.Lock()
	limited := session.lease
	session.mu.Unlock()
	config, deadline := session.config, time.Now().Add(time.Hour)
	config.UserDeadline, limited.UserDeadline = &deadline, &deadline
	permanent := limited
	permanent.UserDeadline = nil
	if err := validateSessionLease(permanent, config, time.Now()); !errors.Is(err, ErrSessionInvalid) || sameLeaseIdentity(limited, permanent) {
		t.Fatalf("a lease that lost its time limit for no reason: %v", err)
	}
	permanent.Permanent = true
	if err := validateSessionLease(permanent, config, time.Now()); err != nil || !sameLeaseIdentity(limited, permanent) {
		t.Fatalf("a temporary tunnel made permanent was refused: %v", err)
	}
}

type permanentClient struct {
	*sessionLeaseClient
	permanent *atomic.Bool
}

func (c permanentClient) Renew(ctx context.Context, lease Lease, idempotencyKey string) (Lease, error) {
	renewed, err := c.sessionLeaseClient.Renew(ctx, lease, idempotencyKey)
	if c.permanent.Load() {
		renewed.UserDeadline, renewed.Permanent = nil, true
	}
	return renewed, err
}

// A background temporary tunnel made permanent outlives its old limit, on the server's lease and on this machine's owner lease,
// whether the machine learned of it long before or only asks at the limit. One not made permanent ends.
func TestBackgroundLeaseMadePermanentOutlivesItsLimit(t *testing.T) {
	for _, test := range []struct {
		name          string
		before, atEnd bool // made permanent long before the limit, or after the last renewal before it
		limited       bool // the server has the limit too; without it only the owner lease ends the temporary tunnel
	}{
		{"long before", true, false, true}, {"just before", false, true, true}, {"never", false, false, true},
		{"moved to the background, permanent", true, false, false}, {"moved to the background, never", false, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var jump atomic.Int64
			base := time.Now().UTC()
			now := func() time.Time { return base.Add(time.Duration(jump.Load())) }
			registry, err := NewRuntimeOwnerSessionRegistry(RuntimeOwnerSessionRegistryConfig{MachineID: "machine_1", RuntimeDone: make(chan struct{})})
			if err != nil {
				t.Fatal(err)
			}
			owners, err := NewOwnerSessionLeaseManager(OwnerSessionLeaseManagerConfig{MachineID: "machine_1", ControlToken: "control_secret", Registry: registry, Now: now})
			if err != nil {
				t.Fatal(err)
			}
			target, limit := LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"}, base.Add(time.Hour)
			owner, err := owners.Acquire(OwnerSessionLeaseRequest{Target: target, Background: true, ExpiresAt: &limit}, "background_1")
			if err != nil {
				t.Fatal(err)
			}
			ownerDone, err := registry.OwnerSessionDoneForTarget("account_1", "machine_1", owner.OwnerSessionID, OwnerSessionLocalLease, target)
			if err != nil {
				t.Fatal(err)
			}
			client := permanentClient{&sessionLeaseClient{renewExtend: 3 * time.Hour}, &atomic.Bool{}}
			client.permanent.Store(test.before)
			config := SessionConfig{
				LeaseClient: client, OwnerMachineID: "machine_1", OwnerSessionID: owner.OwnerSessionID, OwnerSessionKind: OwnerSessionLocalLease,
				Carrier: &sessionCarrier{closed: make(chan struct{}), run: func(ctx context.Context, lease Lease, ready func(Lease) error) error {
					if err := ready(sessionReadyLease(lease)); err != nil {
						return err
					}
					<-ctx.Done()
					return ctx.Err()
				}},
				Target: target, OwnerDone: ownerDone, Now: now, RenewInterval: 200 * time.Millisecond, ShutdownTimeout: time.Second, DisableParentWatch: true,
			}
			if test.limited {
				config.UserDeadline = &limit
			}
			session, err := Start(context.Background(), config)
			if err != nil {
				t.Fatal(err)
			}
			known := func() bool { return session.currentLease().Permanent }
			eventually := func(what string, done func() bool) {
				t.Helper()
				for wait := time.Now().Add(5 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
					if time.Now().After(wait) {
						t.Fatal(what)
					}
				}
			}
			if _, err := session.WaitReady(context.Background()); err != nil {
				t.Fatal(err)
			}
			if test.before {
				eventually("the machine never learned that the temporary tunnel is permanent", known)
			}
			owners.Sweep(now()) // sees the served temporary tunnel
			client.permanent.Store(test.before || test.atEnd)
			jump.Store(int64(time.Hour + time.Second))
			owners.Sweep(now())
			if test.atEnd {
				eventually("the machine did not ask at the limit", known)
			}
			jump.Store(int64(time.Hour + backgroundOwnerGrace))
			owners.Sweep(now())
			select {
			case <-ownerDone:
			default:
				t.Error("the owner lease outlived its grace")
			}
			if !test.before && !test.atEnd {
				eventually("a temporary tunnel past its limit serves on", func() bool {
					select {
					case <-session.done:
						return true
					default:
						return false
					}
				})
				return
			}
			select {
			case <-session.done:
				t.Fatalf("the temporary tunnel ended at its old limit: %v", session.Wait())
			case <-time.After(500 * time.Millisecond):
			}
			if err := session.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPrivateRouteOfALeaseMadePermanentOutlivesItsLimit(t *testing.T) {
	now := time.Now()
	lease := Lease{}
	route := privateAccessRoute{currentLease: func() Lease { return lease }, admission: CarrierAdmission{ExpiresAt: now.Add(-time.Second)}}
	if route.expiresAt(now).After(now) {
		t.Fatal("a temporary tunnel past its limit is still open")
	}
	lease.Permanent = true
	if !route.expiresAt(now).After(now) {
		t.Fatal("a temporary tunnel made permanent closed at its old limit")
	}
}
