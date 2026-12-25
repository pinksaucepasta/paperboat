//go:build darwin || linux || windows

package runtime

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// loopReports counts what one loop's file reports through errorreport (failures, recoveries); the HTTP transport's
// own per-attempt observations come from other files and are not counted.
type loopReports struct {
	mu                 sync.Mutex
	failed, recoveries int
}

func recordLoopReports(t *testing.T, file string) *loopReports {
	t.Helper()
	reports := &loopReports{}
	t.Cleanup(errorreport.Install(nil))
	t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if f.SourceFile != file {
			return
		}
		reports.mu.Lock()
		defer reports.mu.Unlock()
		if f.Outcome == "success" {
			reports.recoveries++
		} else {
			reports.failed++
		}
	}))
	return reports
}

func (r *loopReports) expect(t *testing.T, failed, recoveries int, when string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed != failed || r.recoveries != recoveries {
		t.Fatalf("%s: %d failures and %d recoveries reported, want %d and %d", when, r.failed, r.recoveries, failed, recoveries)
	}
}

// A revocation list that cannot be refreshed keeps revoked operations alive: the streak is reported once however
// long it lasts, and its end once.
func TestRevocationRefreshReportsItsFailureStreakOnce(t *testing.T) {
	_ = diagnosticlog.Flush(t.Context()) // start the log worker outside the bubble (see tailnet's streak test)
	synctest.Test(t, func(t *testing.T) {
		reports := recordLoopReports(t, "revocation_refresh.go")
		var broken atomic.Bool
		broken.Store(true)
		var attempts atomic.Int32
		transport := revocationRoundTripper(func(r *http.Request) (*http.Response, error) {
			attempts.Add(1)
			body := `{"jtis":[]}`
			if broken.Load() {
				body = "{"
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})
		service, err := newRevocationRefreshService("https://control.example.test/v1/helper-trust/revocations", revocationTestAuth{}, revocationTestAuth{}, func() (string, error) { return "operation_streak_test", nil }, auth.NewRevocationCache(), transport, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer service.Shutdown(context.Background())
		for attempts.Load() < 1000 {
			time.Sleep(revocationMaximumRetry)
		}
		reports.expect(t, 1, 0, "1000 failed refreshes")
		broken.Store(false)
		for seen := attempts.Load(); attempts.Load() == seen; {
			time.Sleep(revocationMaximumRetry)
		}
		synctest.Wait()
		reports.expect(t, 1, 1, "after a refresh got through")
	})
}

type flakyKeySet struct {
	broken atomic.Bool
	calls  atomic.Int32
}

func (f *flakyKeySet) Fetch(context.Context) (io.ReadCloser, time.Duration, error) {
	f.calls.Add(1)
	if f.broken.Load() {
		return nil, 0, errors.New("key set unreadable")
	}
	key := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	return io.NopCloser(strings.NewReader(`{"keys":[{"kty":"OKP","crv":"Ed25519","use":"sig","alg":"EdDSA","kid":"k1","x":"` + key + `"}]}`)), 0, nil
}

// Signing keys that cannot be read stop admission after a rotation: reported once per streak, its end once.
func TestJWKSRefreshReportsItsFailureStreakOnce(t *testing.T) {
	_ = diagnosticlog.Flush(t.Context()) // start the log worker outside the bubble (see tailnet's streak test)
	synctest.Test(t, func(t *testing.T) {
		reports := recordLoopReports(t, "production_unix.go")
		keys := &flakyKeySet{}
		keys.broken.Store(true)
		cache, err := auth.NewJWKSCache(auth.JWKSConfig{Fetcher: keys, Clock: productionClock{}, TTL: 5 * time.Minute, RetainMissing: auth.DefaultRetainMissing})
		if err != nil {
			t.Fatal(err)
		}
		service := &jwksRefreshService{cache: cache}
		if err := service.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer service.Shutdown(context.Background())
		for keys.calls.Load() < 1000 {
			time.Sleep(jwksRefreshRetry)
		}
		reports.expect(t, 1, 0, "1000 failed key reads")
		keys.broken.Store(false)
		for seen := keys.calls.Load(); keys.calls.Load() == seen; {
			time.Sleep(jwksRefreshRetry)
		}
		synctest.Wait()
		reports.expect(t, 1, 1, "after a key read got through")
	})
}

type flakyPeerEnrollment struct {
	failures int
	calls    int
}

func (e *flakyPeerEnrollment) Ensure(context.Context) error {
	e.calls++
	if e.calls <= e.failures {
		return &clientapi.APIError{Status: 409, Code: "peer_network_conflict"}
	}
	return nil
}

// A machine without a peer identity has no peer networking: 1000 transient failures are one report, the
// registration that ends them one recovery; a refusal that ends the wait is reported too.
func TestPeerEnrollmentReportsItsFailureStreakOnce(t *testing.T) {
	_ = diagnosticlog.Flush(t.Context()) // start the log worker outside the bubble (see tailnet's streak test)
	synctest.Test(t, func(t *testing.T) {
		reports := recordLoopReports(t, "production_unix.go")
		enrollment := &flakyPeerEnrollment{failures: 1000}
		if err := waitForPeerEnrollment(t.Context(), enrollment, 10*time.Millisecond); err != nil || enrollment.calls != 1001 {
			t.Fatalf("err=%v after %d registrations", err, enrollment.calls)
		}
		reports.expect(t, 1, 1, "1000 transient failures then registered")
	})
	_ = diagnosticlog.Flush(t.Context()) // start the log worker outside the bubble (see tailnet's streak test)
	synctest.Test(t, func(t *testing.T) {
		reports := recordLoopReports(t, "production_unix.go")
		refused := &clientapi.APIError{Status: 403, Code: "machine_revoked"}
		if err := waitForPeerEnrollment(t.Context(), peerEnrollmentFunc(func() error { return refused }), time.Millisecond); !errors.Is(err, refused) {
			t.Fatalf("err=%v, want the refusal", err)
		}
		reports.expect(t, 1, 0, "a refusal ending the wait")
	})
}

type peerEnrollmentFunc func() error

func (f peerEnrollmentFunc) Ensure(context.Context) error { return f() }

// Files waiting for this machine are not delivered while pulls fail: one report per streak, its end once.
func TestStoredFilePullReportsItsFailureStreakOnce(t *testing.T) {
	_ = diagnosticlog.Flush(t.Context()) // start the log worker outside the bubble (see tailnet's streak test)
	synctest.Test(t, func(t *testing.T) {
		reports := recordLoopReports(t, "stored_files.go")
		var broken atomic.Bool
		broken.Store(true)
		var pulls atomic.Int32
		client := clientapi.New("https://control.example.test", clientconfig.Credential{}, &http.Client{Transport: revocationRoundTripper(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":{"transfers":[]}}`)), Request: r}, nil
		})})
		client.SetMachineAuth(revocationTestAuth{})
		control := &storedFileControl{client: client, receiver: &filetransfer.Service{}, operationID: func() (string, error) {
			pulls.Add(1)
			if broken.Load() {
				return "", errors.New("operation identifiers unavailable")
			}
			return "stored-streak-operation", nil
		}, done: make(chan struct{})}
		if err := control.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer control.Shutdown(context.Background())
		for pulls.Load() < 1000 {
			time.Sleep(15 * time.Minute)
		}
		reports.expect(t, 1, 0, "1000 failed pulls")
		broken.Store(false)
		for seen := pulls.Load(); pulls.Load() == seen; {
			time.Sleep(15 * time.Minute)
		}
		synctest.Wait()
		reports.expect(t, 1, 1, "after a pull got through")
	})
}
