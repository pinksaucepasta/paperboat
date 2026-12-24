package tunnellease

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type sessionReaderFunc func([]byte) (int, error)

func (f sessionReaderFunc) Read(value []byte) (int, error) { return f(value) }

type sessionTemporaryError struct{}

func (sessionTemporaryError) Error() string   { return "temporary lease transport failure" }
func (sessionTemporaryError) Timeout() bool   { return true }
func (sessionTemporaryError) Temporary() bool { return true }

var _ net.Error = sessionTemporaryError{}

type sessionLeaseClient struct {
	mu         sync.Mutex
	created    []LeaseRequest
	stopLeases []Lease
	stopKeys   []string
	stopErr    error
	stopDone   chan struct{}
}

func (c *sessionLeaseClient) Create(_ context.Context, request LeaseRequest) (Lease, error) {
	c.mu.Lock()
	c.created = append(c.created, request)
	c.mu.Unlock()
	return sessionTestLease(request), nil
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
		AccessMode: cmp.Or(request.AccessMode, "public"), Endpoint: "https://quiet-river-7.tunnel.example.test", EndpointState: "ready", ETag: formatLeaseETag("prv_session_1", 1), Generation: 1,
		LeaseDeadline: deadline, UserDeadline: userDeadline, State: "connecting",
		CreatedAt: now, LastRenewedAt: now,
	}
}

func sessionReadyLease(lease Lease) Lease {
	lease.State = "ready"
	return lease
}

func newSessionTest(t *testing.T, carrierRun func(context.Context, Lease, func(Lease) error) error) (*Session, *sessionLeaseClient, *sessionCarrier) {
	t.Helper()
	client := &sessionLeaseClient{}
	carrier := &sessionCarrier{closed: make(chan struct{}), run: carrierRun}
	session, err := Start(context.Background(), SessionConfig{
		LeaseClient: client, Carrier: carrier, OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target:          LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		ShutdownTimeout: time.Second, ReconnectBackoff: time.Millisecond,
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
		Target:          LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		ShutdownTimeout: time.Second, DisableParentWatch: true,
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
	if len(client.stopLeases) != 0 {
		t.Fatalf("stop calls = %d, want none: the daemon's keeper ends the tunnel", len(client.stopLeases))
	}
	client.mu.Unlock()
}

func TestSessionOwnerLossStopsCarrier(t *testing.T) {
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
		ShutdownTimeout: time.Second, DisableParentWatch: true,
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
	if len(client.stopLeases) != 0 {
		t.Fatalf("stop calls = %#v, want none: the daemon's keeper ends the tunnel", client.stopLeases)
	}
	client.mu.Unlock()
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
		ShutdownTimeout: time.Second, DisableParentWatch: true,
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
		Now:             func() time.Time { return base.Add(time.Duration(jump.Load())) },
		ShutdownTimeout: time.Second, DisableParentWatch: true,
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

func TestSessionParentDeathStops(t *testing.T) {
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
		ParentPollInterval: time.Millisecond, ShutdownTimeout: time.Second,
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
	if len(client.stopLeases) != 0 {
		t.Fatalf("stop calls = %d, want none: the daemon's keeper ends the tunnel", len(client.stopLeases))
	}
	client.mu.Unlock()
}

// A terminal lease says endpoint_state "ended" with no endpoint: it is still a valid lease.
func TestSessionAcceptsEndedLeaseAsTerminal(t *testing.T) {
	session, _, _ := newSessionTest(t, nil)
	defer session.Stop(context.Background())
	ended := session.currentLease()
	ended.Endpoint, ended.EndpointState, ended.State = "", "ended", "stopped"
	if err := validateSessionLease(ended, session.config, time.Now()); err != nil {
		t.Fatalf("ended stopped lease refused: %v", err)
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
