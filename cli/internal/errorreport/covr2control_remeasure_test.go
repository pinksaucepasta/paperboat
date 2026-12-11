package errorreport

import (
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

type covR2ControlBody struct{ closed bool }

func (b *covR2ControlBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *covR2ControlBody) Close() error             { b.closed = true; return nil }

// covR2ControlRoundTripper records the one request remeasureServerClock makes. It always returns a
// dated response, alongside err when set, so a build that observes the date before checking err
// changes the learned offset instead of merely failing an err == nil check.
type covR2ControlRoundTripper struct {
	date        string
	err         error
	calls       int
	method      string
	url         string
	deadline    time.Time
	hasDeadline bool
	body        *covR2ControlBody
}

func (f *covR2ControlRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls++
	f.method = req.Method
	f.url = req.URL.String()
	f.deadline, f.hasDeadline = req.Context().Deadline()
	f.body = &covR2ControlBody{}
	header := http.Header{}
	if f.date != "" {
		header.Set("Date", f.date)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: f.body}, f.err
}

func covR2ControlSetLastOwned(t *testing.T, owned *ownedTransport) {
	t.Helper()
	old := lastOwned.Load()
	lastOwned.Store(owned)
	t.Cleanup(func() { lastOwned.Store(old) })
}

// covR2ControlResetServerClock puts the process-wide learned offset back to zero (a current Date
// measures below Threshold) and leaves it there after the test.
func covR2ControlResetServerClock(t *testing.T) {
	t.Helper()
	reset := func() {
		now := time.Now()
		serverclock.Observe(now.UTC().Format(http.TimeFormat), now, time.Now())
	}
	reset()
	t.Cleanup(reset)
}

func covR2ControlServerDate(at time.Time) string { return at.UTC().Format(http.TimeFormat) }

// The point of remeasureServerClock: when the wall clock was stepped, ask the stored server for its
// time again. The request must go to that server's /v1/server-version, bounded, its body closed, and
// its Date learned (a wrong URL/base leaves a skewed machine's proofs refused forever).
func TestCovR2ControlRemeasureServerClockObservesServerDate(t *testing.T) {
	covR2ControlResetServerClock(t)
	if got := serverclock.Offset(); got != 0 {
		t.Fatalf("offset before = %v, want 0 after reset", got)
	}
	fake := &covR2ControlRoundTripper{date: covR2ControlServerDate(time.Now().Add(2 * time.Minute))}
	covR2ControlSetLastOwned(t, &ownedTransport{scheme: "https", host: "api.example.test:8443", base: fake})

	remeasureServerClock()

	if fake.calls != 1 {
		t.Fatalf("round trips = %d, want exactly 1", fake.calls)
	}
	if fake.method != http.MethodGet {
		t.Fatalf("method = %q, want GET", fake.method)
	}
	if want := "https://api.example.test:8443/v1/server-version"; fake.url != want {
		t.Fatalf("url = %q, want %q", fake.url, want)
	}
	if !fake.hasDeadline || time.Until(fake.deadline) <= 0 || time.Until(fake.deadline) > 5*time.Second {
		t.Fatalf("request deadline ok=%v in %v, want a live deadline within the 5s bound", fake.hasDeadline, time.Until(fake.deadline))
	}
	if fake.body == nil || !fake.body.closed {
		t.Fatal("response body was not closed")
	}
	if !serverclock.Learned() {
		t.Fatal("server clock was not learned from the Date header")
	}
	if offset := serverclock.Offset(); offset < 100*time.Second || offset > 140*time.Second {
		t.Fatalf("learned offset = %v, want about 2 minutes from the scripted Date", offset)
	}
}

// With nothing owned yet there is no server to ask: no request, no panic, offset untouched.
func TestCovR2ControlRemeasureServerClockWithoutOwnedTransport(t *testing.T) {
	covR2ControlResetServerClock(t)
	covR2ControlSetLastOwned(t, nil)
	before := serverclock.Offset()

	remeasureServerClock() // a missing nil check panics dereferencing t.scheme

	if after := serverclock.Offset(); after != before {
		t.Fatalf("offset changed from %v to %v with no owned transport", before, after)
	}
}

// Errors are swallowed by design, but nothing may be learned from a failed or unbuildable request.
func TestCovR2ControlRemeasureServerClockSwallowsErrors(t *testing.T) {
	sentinel := errors.New("covR2Control round trip failed")
	t.Run("round trip error learns nothing", func(t *testing.T) {
		covR2ControlResetServerClock(t)
		fake := &covR2ControlRoundTripper{
			date: covR2ControlServerDate(time.Now().Add(5 * time.Minute)),
			err:  sentinel,
		}
		covR2ControlSetLastOwned(t, &ownedTransport{scheme: "https", host: "api.example.test", base: fake})
		before := serverclock.Offset()

		remeasureServerClock()

		if fake.calls != 1 {
			t.Fatalf("round trips = %d, want the one attempted request", fake.calls)
		}
		if fake.body == nil || fake.body.closed {
			t.Fatal("body of a failed round trip must not be closed as if answered")
		}
		if after := serverclock.Offset(); after != before {
			t.Fatalf("offset changed from %v to %v on a failed round trip", before, after)
		}
	})
	t.Run("unbuildable request never reaches the transport", func(t *testing.T) {
		covR2ControlResetServerClock(t)
		fake := &covR2ControlRoundTripper{date: covR2ControlServerDate(time.Now().Add(5 * time.Minute))}
		covR2ControlSetLastOwned(t, &ownedTransport{scheme: "https", host: "api\x01.example.test", base: fake})
		before := serverclock.Offset()

		remeasureServerClock() // a missing err check round-trips a nil request and panics in the fake

		if fake.calls != 0 {
			t.Fatalf("round trips = %d, want 0 for a request that could not be built", fake.calls)
		}
		if after := serverclock.Offset(); after != before {
			t.Fatalf("offset changed from %v to %v on an unbuildable request", before, after)
		}
	})
}
