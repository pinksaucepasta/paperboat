package tailnet

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// Tests in this package exercise the triggers themselves; the shared budget is tested on its own below.
var production = renewalBudget

// productionBudget is a full budget of the size this package runs with outside its tests.
func productionBudget() *tokenBucket {
	return &tokenBucket{refill: production.refill, burst: production.burst, announcedBurst: production.announcedBurst}
}

func TestMain(m *testing.M) {
	renewalBudget = &tokenBucket{refill: time.Nanosecond, burst: 1e9}
	regionalWarningDelay = 0 // tests read the reasons as soon as they are set
	os.Exit(m.Run())
}

// useBudget gives the test its own budget and applies it to the test's (CLI-role) engines.
func useBudget(t *testing.T, b *tokenBucket) {
	previous, previousEngine := renewalBudget, budgetedEngine
	renewalBudget = b
	budgetedEngine = func(*Authority) bool { return true }
	t.Cleanup(func() { renewalBudget, budgetedEngine = previous, previousEngine })
}

// A storm of on-demand requests from two engines stays within one renewal per refill plus the burst: at the
// production 12 s refill that is at most 5 a minute per process, 10 per machine.
func TestRenewalStormFromEveryEngineStaysWithinTheBudget(t *testing.T) {
	useBudget(t, &tokenBucket{refill: 1500 * time.Millisecond, burst: 2})
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	var done []chan error
	var engines []*Authority
	for range 2 {
		a, c, signer, _ := networkTestAuthority(t)
		if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
			t.Fatal(err)
		}
		client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
			calls.Add(1)
			c.Generation++
			return networkToken(t, signer, c), nil
		}}
		ch := make(chan error, 1)
		go func() { ch <- a.Run(ctx, client) }()
		done, engines = append(done, ch), append(engines, a)
	}
	defer func() {
		cancel()
		for _, ch := range done {
			<-ch
		}
	}()
	start := time.Now()
	for time.Since(start) < 6*time.Second {
		for _, a := range engines {
			a.RequestRefresh()
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Unbudgeted the two engines would renew 12 times (once a second each); the budget allows the burst
	// of 2 plus one per 1.5 s refill, 6 in 6 s.
	if got := calls.Load(); got > 7 || got < 4 {
		t.Fatalf("%d renewals in 6 s from two storming engines, want at most 6", got)
	}
}

// A request waiting on the budget is coalesced, never dropped: the renewal still happens once a token is back.
func TestRenewalOverBudgetIsDeferredNotDropped(t *testing.T) {
	b := &tokenBucket{refill: 300 * time.Millisecond, burst: 1}
	useBudget(t, b)
	a, c, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		calls.Add(1)
		c.Generation++
		return networkToken(t, signer, c), nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, client) }()
	defer func() { cancel(); <-done }()
	waitFor(t, 5*time.Second, "first renewal", func() bool { return calls.Load() >= 1 })
	time.Sleep(onDemandRefreshSpacing) // past the on-demand spacing; the bucket is now refilled
	b.take(time.Now(), false)          // another engine spent the token
	before := calls.Load()
	a.RequestRefresh()
	waitFor(t, 5*time.Second, "deferred renewal", func() bool { return calls.Load() > before })
}

// A 429 holds every engine's renewals for the server's Retry-After.
func TestRateLimitedRenewalHoldsTheBudgetForRetryAfter(t *testing.T) {
	b := &tokenBucket{refill: time.Millisecond, burst: 5}
	useBudget(t, b)
	a, c, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		return "", &api.APIError{Status: 429, Code: "rate_limited", RetryAfter: 7 * time.Second}
	}}
	_ = a.Refresh(t.Context(), client)
	if wait := b.take(time.Now(), false); wait < 6*time.Second || wait > 7*time.Second {
		t.Fatalf("budget wait after a 429 with Retry-After 7s = %v", wait)
	}
}

// A 503 that names a Retry-After (the server shedding a restart's reconnect burst) holds the budget like a 429;
// one without it keeps the ordinary backoff.
func TestShedRenewalHoldsTheBudgetForRetryAfter(t *testing.T) {
	for _, test := range []struct {
		name       string
		retryAfter time.Duration
		held       bool
	}{{"with Retry-After", 7 * time.Second, true}, {"without", 0, false}} {
		t.Run(test.name, func(t *testing.T) {
			b := &tokenBucket{refill: time.Millisecond, burst: 5}
			useBudget(t, b)
			a, c, signer, _ := networkTestAuthority(t)
			if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
				t.Fatal(err)
			}
			client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
				return "", &api.APIError{Status: 503, Code: "peer_network_unavailable", RetryAfter: test.retryAfter}
			}}
			_ = a.Refresh(t.Context(), client)
			wait := b.take(time.Now(), false)
			if test.held && (wait < 6*time.Second || wait > 7*time.Second) || !test.held && wait > time.Second {
				t.Fatalf("budget wait after a 503 %s = %v", test.name, wait)
			}
		})
	}
}

// A storm of direct refreshes (one per new operation grant, as the host's stream admission made) waits for the
// budget instead of bypassing it.
func TestDirectRefreshStormStaysWithinTheBudget(t *testing.T) {
	useBudget(t, &tokenBucket{refill: 500 * time.Millisecond, burst: 2})
	a, c, signer, _ := networkTestAuthority(t)
	var calls atomic.Int32
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		calls.Add(1)
		c.Generation++
		return networkToken(t, signer, c), nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		_ = a.Refresh(ctx, client)
	}
	// 2 burst + 2 s / 500 ms = 6.
	if got := calls.Load(); got > 7 {
		t.Fatalf("%d direct refreshes in 2 s, want at most 6", got)
	}
}

// A series of saved policies is renewed save by save at the production budget: one every 8 s for three minutes, or five in
// 10 s. It used up what announced changes could borrow from the other renewals; then each waited up to 12 s, those others up
// to 36 s, and the relay refused the members, who had the new policy already. No renewal but the announced ones waits longer.
func TestEveryPolicyOfASeriesIsRenewedAtOnce(t *testing.T) {
	for _, series := range []struct {
		every time.Duration
		saves int
	}{{8 * time.Second, 23}, {2 * time.Second, 5}} {
		b, now := productionBudget(), time.Unix(1_800_000_000, 0)
		for n := range series.saves {
			if wait := b.takeAnnounced(now); wait != 0 {
				t.Fatalf("one save every %v: save %d waits %v", series.every, n+1, wait)
			}
			now = now.Add(series.every)
		}
		if wait := b.take(now, false); wait != 0 {
			t.Fatalf("one save every %v: another renewal after them waits %v", series.every, wait)
		}
	}
}

// With every trigger pulled all the time, a machine's two processes stay within what the server allows it (30 a minute,
// a burst of 20): a 429 would hold every renewal. Each has 8 announced and 2 other tokens and gets 5 a minute of either:
// lasting, 2 * (5 + 5) = 20 a minute. At first announced ones come every 2 s, so the 8 last about 20 s, in which both
// processes make 2 * (10 + 2 + 2) = 28 calls and the server allows 20 + 10 = 30.
func TestBothProcessesOfAMachineStayWithinTheServersLimit(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	processes := []*tokenBucket{productionBudget(), productionBudget()}
	allowed, calls := 20.0, 0
	const seconds = 1200
	for second := range seconds {
		now := start.Add(time.Duration(second) * time.Second)
		allowed = min(20, allowed+0.5)
		for _, b := range processes {
			if second%int(urgentRefreshSpacing/time.Second) == 0 && b.takeAnnounced(now) == 0 {
				allowed--
				calls++
			}
			if b.take(now, false) == 0 {
				allowed--
				calls++
			}
		}
		if allowed < 0 {
			t.Fatalf("over the server's limit after %d s and %d calls", second, calls)
		}
	}
	if perMinute := float64(calls) / (seconds / 60); perMinute > 21 {
		t.Fatalf("%.1f calls a minute", perMinute)
	}
}

// A server-announced change is renewed at once even with the budget spent (it has a token of its own);
// announcements after it coalesce into one renewal that waits for the spacing and then for the budget.
func TestUrgentRefreshHasItsOwnTokenThenWaitsForTheBudget(t *testing.T) {
	useBudget(t, &tokenBucket{refill: 4 * time.Second, burst: 1})
	a, c, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		calls.Add(1)
		c.Generation++
		return networkToken(t, signer, c), nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, client) }()
	defer func() { cancel(); <-done }()
	waitFor(t, 5*time.Second, "first renewal", func() bool { return calls.Load() >= 1 }) // spends the only token
	a.RequestUrgentRefresh()
	waitFor(t, time.Second, "urgent renewal with the budget spent", func() bool { return calls.Load() >= 2 })
	spent := time.Now()
	a.RequestUrgentRefresh()
	a.RequestUrgentRefresh()
	a.RequestUrgentRefresh()
	time.Sleep(urgentRefreshSpacing + 500*time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("%d renewals after %v; an announcement with its token spent did not wait for it", got, time.Since(spent))
	}
	waitFor(t, 5*time.Second, "deferred urgent renewal", func() bool { return calls.Load() >= 3 })
	time.Sleep(onDemandRefreshSpacing + 200*time.Millisecond)
	if got := calls.Load(); got != 3 {
		t.Fatalf("%d renewals; the announcements did not coalesce", got)
	}
}

// A steady stream of server announcements (churn elsewhere in an account) is held to the renewal budget, not only
// to the 2 s spacing: an 89-machine account had every endpoint renewing about every 36 s from such churn.
func TestAnnouncementStormStaysWithinTheBudget(t *testing.T) {
	useBudget(t, &tokenBucket{refill: 4 * time.Second, burst: 1})
	a, c, signer, _ := networkTestAuthority(t)
	if err := a.Apply(t.Context(), networkToken(t, signer, c)); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		calls.Add(1)
		c.Generation++
		return networkToken(t, signer, c), nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, client) }()
	defer func() { cancel(); <-done }()
	for start := time.Now(); time.Since(start) < 8*time.Second; time.Sleep(5 * time.Millisecond) {
		a.RequestUrgentRefresh()
	}
	// The spacing alone allows 1 + 8 s / 2 s = 5 renewals; the budget allows the first token, one announced and
	// one per 4 s refill: 4.
	if got := calls.Load(); got > 4 || got < 2 {
		t.Fatalf("%d renewals in 8 s of announcements, want at most 4", got)
	}
}

// A refresh before admitting a stream for a just-added grant never waits for the budget (F9-04: a private access
// flow on a host whose tokens were spent waited for one and timed out), only for a 429's hold.
func TestAdmissionRefreshSkipsTheBudgetButHonoursA429(t *testing.T) {
	b := &tokenBucket{refill: time.Hour, burst: 1}
	useBudget(t, b)
	b.take(time.Now(), false) // spent
	a, c, signer, _ := networkTestAuthority(t)
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		c.Generation++
		return networkToken(t, signer, c), nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := a.RefreshForAdmission(ctx, client); err != nil {
		t.Fatalf("admission refresh with the budget spent: %v", err)
	}
	b.hold(time.Now(), time.Hour)
	held, cancelHeld := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancelHeld()
	if err := a.RefreshForAdmission(held, client); err == nil {
		t.Fatal("admission refresh ignored a 429 hold")
	}
}

// A 429 on a stream's admission renewal waits only the server's Retry-After and retries, instead of refusing the
// stream and holding every admission for the 12 s refill (a test VM feat9: 20:35:55.3 refusal, then 11.8 s sends).
// Cadence renewals still keep the refill floor.
func TestAdmissionRefreshRetriesAfterTheServersRetryAfter(t *testing.T) {
	b := &tokenBucket{refill: time.Hour, burst: 1}
	useBudget(t, b)
	a, c, signer, _ := networkTestAuthority(t)
	var calls atomic.Int32
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		if calls.Add(1) == 1 {
			return "", &api.APIError{Status: 429, Code: "rate_limited", RetryAfter: 300 * time.Millisecond}
		}
		c.Generation++
		return networkToken(t, signer, c), nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if err := a.RefreshForAdmission(ctx, client); err != nil {
		t.Fatalf("admission renewal after a 429: %v", err)
	}
	if took := time.Since(start); took < 300*time.Millisecond || took > time.Second || calls.Load() != 2 {
		t.Fatalf("admission renewal took %v in %d requests, want the 300 ms Retry-After and one retry", took, calls.Load())
	}
	if wait := b.take(time.Now(), false); wait < 59*time.Minute {
		t.Fatalf("cadence renewal wait after a 429 = %v, want the refill floor", wait)
	}
}

// Admissions of a burst of new operations share one renewal: one that started after a stream arrived already
// carries every grant committed before it.
func TestConcurrentAdmissionRefreshesShareOneRequest(t *testing.T) {
	useBudget(t, &tokenBucket{refill: time.Hour, burst: 1})
	a, c, signer, _ := networkTestAuthority(t)
	var calls atomic.Int32
	var mu sync.Mutex
	client := networkAPIFunc{configuration: func(context.Context, string) (string, error) {
		calls.Add(1)
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		c.Generation++
		return networkToken(t, signer, c), nil
	}}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if err := a.RefreshForAdmission(t.Context(), client); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := calls.Load(); got > 2 {
		t.Fatalf("%d renewals for 10 concurrent admissions, want at most 2", got)
	}
	// A stream arriving after the last renewal started still gets its own.
	before := calls.Load()
	if err := a.RefreshForAdmission(t.Context(), client); err != nil || calls.Load() != before+1 {
		t.Fatalf("later admission reused an older renewal: %v", err)
	}
}
