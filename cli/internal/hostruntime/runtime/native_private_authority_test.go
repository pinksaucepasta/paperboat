//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/shared/admission"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// privateTCPStream serves one private_tcp stream through current on a session-long context and
// returns the user end once the host reported ready.
func privateTCPStream(t *testing.T, current server.NativePrivateTCPCurrent, origin string) (net.Conn, <-chan error) {
	t.Helper()
	binding := fencedBinding(nativeprivate.Binding{Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "tun_1", ResourceGeneration: 2, RouteID: "route_1", RouteGeneration: 3, TargetGeneration: 4, OwnerEndpointID: "machine_1", Protocol: "tcp", TargetScheme: "tcp", TargetAddress: origin, ExpiresAt: time.Now().UTC().Add(time.Minute)})
	target, _ := json.Marshal(binding)
	header, err := streamauth.NewNativePrivate("operation_1", "private_tcp", "stream_1", "credential", binding.ExpiresAt, 1<<20, target)
	if err != nil {
		t.Fatal(err)
	}
	user, host := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- server.ServeNativePrivateTCP(context.Background(), header, host, current, productionNativePrivateDial)
	}()
	var ready [1]byte
	_ = user.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(user, ready[:]); err != nil || ready[0] != 0 {
		t.Fatalf("ready=%v err=%v", ready, err)
	}
	return user, done
}

// privateTCPOrigin accepts connections and holds them open, or closes each at once.
func privateTCPOrigin(t *testing.T, hold bool) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			if !hold {
				_ = connection.Close()
				continue
			}
			t.Cleanup(func() { _ = connection.Close() })
		}
	}()
	return listener.Addr().String()
}

// One host polled authority every second for every stream a session had ever opened: the poller
// lived on the session context and nothing stopped it when its stream ended.
func TestNativePrivateStreamsLeaveNoAuthorityPollers(t *testing.T) {
	origin := privateTCPOrigin(t, false)
	var validations atomic.Int64
	current := productionNativeCurrent(func(context.Context, nativeprivate.Binding) error {
		validations.Add(1)
		return nil
	})
	for range 5 {
		user, done := privateTCPStream(t, current, origin)
		_ = user.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("stream did not end after the user closed it")
		}
	}
	time.Sleep(admission.RevocationInterval) // a check that had begun when its stream ended is over
	settled := validations.Load()
	time.Sleep(3 * admission.RevocationInterval)
	if after := validations.Load(); after != settled {
		t.Fatalf("closed streams kept polling authority: %d validations after close", after-settled)
	}
}

func TestNativePrivateRevocationCutsLiveStream(t *testing.T) {
	origin := privateTCPOrigin(t, true)
	var allowed atomic.Bool
	allowed.Store(true)
	current := productionNativeCurrent(func(context.Context, nativeprivate.Binding) error {
		if allowed.Load() {
			return nil
		}
		return server.ErrNativePrivateBinding
	})
	user, done := privateTCPStream(t, current, origin)
	defer user.Close()
	allowed.Store(false)
	_ = user.SetReadDeadline(time.Now().Add(3 * admission.RevocationInterval))
	var one [1]byte
	if _, err := user.Read(one[:]); err == nil || isTimeout(err) {
		t.Fatal("revoked access left the live stream open", err)
	}
	select {
	case <-done:
	case <-time.After(3 * admission.RevocationInterval):
		t.Fatal("handler did not stop after revocation")
	}
}

func isTimeout(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}

func TestMachineServiceGrantsCoalescePerExactBinding(t *testing.T) {
	changed := make(chan struct{}, 1)
	grants := &machineServiceGrants{changed: changed}
	var mu sync.Mutex
	calls := map[string]int{}
	answer := map[string]error{}
	lifetime := 30 * time.Second
	authorize := func(binding nativeprivate.Binding) func(context.Context) (nativePrivateAuthority, error) {
		return func(context.Context) (nativePrivateAuthority, error) {
			time.Sleep(20 * time.Millisecond) // concurrent callers overlap this lookup
			mu.Lock()
			defer mu.Unlock()
			calls[binding.UserID]++
			return nativePrivateAuthority{ExpiresAt: serverclock.Now().Add(lifetime)}, answer[binding.UserID]
		}
	}
	callsOf := func(user string) int { mu.Lock(); defer mu.Unlock(); return calls[user] }
	a := nativeprivate.Binding{UserID: "user_a", RouteID: "tcp:3000", ExpiresAt: time.Now().Add(time.Minute)}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := grants.check(context.Background(), a, authorize(a)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for range 20 {
		if _, err := grants.check(context.Background(), a, authorize(a)); err != nil {
			t.Fatal(err)
		}
	}
	if callsOf("user_a") != 1 {
		t.Fatalf("40 streams on one binding made %d authorize calls, want 1", callsOf("user_a"))
	}
	// Another actor on the same target is another binding.
	b := a
	b.UserID = "user_b"
	if _, err := grants.check(context.Background(), b, authorize(b)); err != nil || callsOf("user_b") != 1 {
		t.Fatal("a different binding reused another actor's grant", err, callsOf("user_b"))
	}
	grants.mu.Lock()
	kept := serverclock.Until(grants.until[keyOf(b)].ExpiresAt)
	grants.mu.Unlock()
	if kept <= 0 || kept > machineServiceGrantFreshness {
		t.Fatal("grant kept outside its freshness bound", kept)
	}
	// A revocation the host hears about refuses the next stream at once.
	mu.Lock()
	answer["user_a"] = admission.ErrRevoked
	mu.Unlock()
	changed <- struct{}{}
	if _, err := grants.check(context.Background(), a, authorize(a)); !errors.Is(err, admission.ErrRevoked) || callsOf("user_a") != 2 {
		t.Fatal("a machine event did not drop the remembered grant", err, callsOf("user_a"))
	}
	if _, err := grants.check(context.Background(), a, authorize(a)); !errors.Is(err, admission.ErrRevoked) || callsOf("user_a") != 3 {
		t.Fatal("a denial was remembered", err, callsOf("user_a"))
	}
	// A grant is reused no longer than the server's own expiry.
	mu.Lock()
	lifetime = 50 * time.Millisecond
	mu.Unlock()
	c := a
	c.UserID = "user_c"
	_, _ = grants.check(context.Background(), c, authorize(c))
	time.Sleep(80 * time.Millisecond)
	_, _ = grants.check(context.Background(), c, authorize(c))
	if callsOf("user_c") != 2 {
		t.Fatal("a grant outlived the server's expiry", callsOf("user_c"))
	}
	// A caller that leaves does not fail the others waiting on the same lookup.
	d := a
	d.UserID = "user_d"
	leaving, leave := context.WithCancel(context.Background())
	leave()
	if _, err := grants.check(leaving, d, authorize(d)); !errors.Is(err, context.Canceled) {
		t.Fatal("a cancelled caller waited", err)
	}
	if _, err := grants.check(context.Background(), d, authorize(d)); err != nil || callsOf("user_d") != 1 {
		t.Fatal("the remaining caller did not share the running lookup", err, callsOf("user_d"))
	}
}

func keyOf(binding nativeprivate.Binding) nativeprivate.Binding {
	binding.ExpiresAt = binding.ExpiresAt.UTC()
	return binding
}

// fencedBinding completes a machine-service binding the way the server issues one.
func fencedBinding(b nativeprivate.Binding) nativeprivate.Binding {
	_, port, _ := net.SplitHostPort(b.TargetAddress)
	b.ResourceID, b.RouteID = b.OwnerEndpointID, b.Protocol+":"+port
	b.UserID, b.CLIClientSessionID, b.AccessSessionID, b.BootID = "user_test", "cli_test", "access_test", "boot_test"
	b.InstallationGeneration, b.PolicyGeneration, b.AnnouncementGeneration = 1, 1, 1
	return b
}

// An exit node in use goes on for a login while the server does not answer, to new destinations of a port it allowed, for an
// hour. A refusal ends it at once, a change of access until the server answers again, and nothing else gets this.
func TestExitInUseOutlivesAServerThatIsAway(t *testing.T) {
	away := errors.New("server away")
	changed := make(chan struct{}, 1)
	grants := &machineServiceGrants{changed: changed}
	asked := 0
	check := func(binding nativeprivate.Binding, answer error) (nativePrivateAuthority, error) {
		return grants.check(t.Context(), binding, func(context.Context) (nativePrivateAuthority, error) {
			asked++
			if answer != nil {
				return nativePrivateAuthority{}, answer
			}
			return nativePrivateAuthority{ExpiresAt: serverclock.Now().Add(time.Minute), Denied: []string{"203.0.113.9"}}, nil
		})
	}
	to := func(kind, login, port, host string) nativeprivate.Binding {
		return nativeprivate.Binding{ResourceKind: kind, UserID: "user", CLIClientSessionID: login, AccessSessionID: "access", RouteID: "tcp:" + port, TargetAddress: host + ":" + port, ExpiresAt: time.Now().Add(time.Minute)}
	}
	exit := nativeprivate.KindExit
	if _, err := check(to(exit, "cli", "443", "new.example.com"), away); !errors.Is(err, away) {
		t.Fatalf("an access the server never confirmed: %v", err)
	}
	for _, kind := range []string{exit, nativeprivate.KindLANService} {
		if _, err := check(to(kind, "cli", "443", "example.com"), nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := check(to(exit, "cli", "443", "new.example.com"), away)
	if err != nil || len(got.Denied) != 1 {
		t.Fatalf("a new destination while the server is away: %+v %v", got, err)
	}
	before := asked
	if _, err := check(to(exit, "cli", "443", "other.example.com"), away); err != nil || asked != before {
		t.Fatalf("the silent server was asked again at once: %v", err)
	}
	for name, binding := range map[string]nativeprivate.Binding{
		"another login": to(exit, "cli2", "443", "new.example.com"), "another port": to(exit, "cli", "22", "new.example.com"),
		"a published service": to(nativeprivate.KindLANService, "cli", "443", "new.example.com"),
	} {
		if _, err := check(binding, away); !errors.Is(err, away) {
			t.Fatalf("%s was let in: %v", name, err)
		}
	}

	grants.silent = time.Time{}
	if _, err := check(to(exit, "cli", "443", "a.example.com"), admission.ErrRevoked); !errors.Is(err, admission.ErrRevoked) {
		t.Fatal(err)
	}
	if _, err := check(to(exit, "cli", "443", "b.example.com"), away); !errors.Is(err, away) {
		t.Fatalf("still let in after a refusal: %v", err)
	}
	if _, err := check(to(exit, "cli", "443", "c.example.com"), nil); err != nil {
		t.Fatal(err)
	}
	changed <- struct{}{}
	if _, err := check(to(exit, "cli", "443", "d.example.com"), away); !errors.Is(err, away) {
		t.Fatalf("still let in after the access changed: %v", err)
	}
	if _, err := check(to(exit, "cli", "443", "e.example.com"), nil); err != nil {
		t.Fatal(err)
	}
	for access, answer := range grants.exits {
		answer.ExpiresAt = answer.ExpiresAt.Add(-outageLimit)
		grants.exits[access] = answer
	}
	if _, err := check(to(exit, "cli", "443", "f.example.com"), away); err == nil {
		t.Fatalf("still let in after the limit: %v", err)
	}
}

// What is open ends, whatever its kind, an hour after the server last confirmed it, also when the server hangs and when the
// access changed in between; until then a silent server ends nothing.
func TestOpenStreamsEndAnHourAfterTheLastAnswer(t *testing.T) {
	away := errors.New("server away")
	for _, kind := range []string{nativeprivate.KindExit, nativeprivate.KindLANService, "machine_service"} {
		changed := make(chan struct{}, 1)
		grants := &machineServiceGrants{changed: changed}
		binding := nativeprivate.Binding{ResourceKind: kind, UserID: "user", AccessSessionID: "access", RouteID: "udp:443", TargetAddress: "203.0.113.5:443", ExpiresAt: time.Now().Add(-time.Minute)}
		poll := func(ctx context.Context, answer error) error {
			_, err := grants.check(ctx, binding, func(context.Context) (nativePrivateAuthority, error) {
				if answer == nil {
					return nativePrivateAuthority{ExpiresAt: serverclock.Now().Add(time.Minute)}, nil
				}
				if answer == context.DeadlineExceeded {
					time.Sleep(200 * time.Millisecond) // longer than the caller waits
				}
				return nativePrivateAuthority{}, answer
			})
			return err
		}
		if err := poll(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		changed <- struct{}{}
		if err := poll(t.Context(), away); errors.Is(err, admission.ErrRevoked) {
			t.Fatalf("%s: ended by a short outage", kind)
		}
		for access, at := range grants.confirmed {
			grants.confirmed[access] = at.Add(-outageLimit)
		}
		if err := poll(t.Context(), away); !errors.Is(err, admission.ErrRevoked) {
			t.Fatalf("%s: goes on after the limit: %v", kind, err)
		}
		if err := poll(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		clear(grants.until)
		for access, at := range grants.confirmed {
			grants.confirmed[access] = asleepSince(at, outageLimit)
		}
		if err := poll(t.Context(), away); !errors.Is(err, admission.ErrRevoked) {
			t.Fatalf("%s: a sleeping computer stretched the limit: %v", kind, err)
		}
		hang, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		if err := poll(hang, context.DeadlineExceeded); !errors.Is(err, admission.ErrRevoked) {
			t.Fatalf("%s: goes on after the limit while the server hangs: %v", kind, err)
		}
		cancel()
	}
}

// asleepSince is at on a computer that slept for a time since then: the wall clock went on, the monotonic clock stood still.
func asleepSince(at time.Time, slept time.Duration) time.Time {
	(*struct{ wall uint64 })(unsafe.Pointer(&at)).wall -= uint64(slept/time.Second) << 30 // time.Time's layout with a monotonic reading
	return at
}
