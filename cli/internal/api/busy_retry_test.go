package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func busyServer(t *testing.T, busyAnswers int32, code string, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) <= busyAnswers {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"busy"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"id":"enr_1","device_code":"dc","user_code":"UC"}}`))
	}))
	t.Cleanup(server.Close)
	return server
}

// Pairing and enrollment requests the server refused with 503 database_busy (its transaction rolled back) are sent
// again after Retry-After; other 503s are final, and repeats are bounded.
func TestEnrollmentRetriesDatabaseBusy(t *testing.T) {
	var calls atomic.Int32
	server := busyServer(t, 1, "database_busy", &calls)
	client := New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	start := time.Now()
	if _, err := client.StartMachineEnrollment(context.Background(), "key_1"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || time.Since(start) < time.Second {
		t.Fatalf("calls=%d elapsed=%s: want one retry after Retry-After", calls.Load(), time.Since(start))
	}

	calls.Store(0)
	server = busyServer(t, 1, "database_busy", &calls)
	if _, err := DeviceAuthorize(context.Background(), server.URL, "label", "cli", "linux", DeviceJoin{Enroll: true}, server.Client()); err != nil || calls.Load() != 2 {
		t.Fatalf("device authorize calls=%d err=%v", calls.Load(), err)
	}

	calls.Store(0)
	server = busyServer(t, 100, "maintenance", &calls)
	client = New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	if _, err := client.StartMachineEnrollment(context.Background(), "key_1"); err == nil || calls.Load() != 1 {
		t.Fatalf("other 503: calls=%d err=%v", calls.Load(), err)
	}
}

func TestBusyRetryIsBounded(t *testing.T) {
	calls := 0
	busy := &APIError{Status: http.StatusServiceUnavailable, Code: "database_busy"}
	err := retryBusy(context.Background(), func() error { calls++; return busy })
	if err != busy || calls != busyAttempts {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls = 0
	_ = retryBusy(ctx, func() error { calls++; return busy })
	if calls != 1 {
		t.Fatalf("cancelled ctx: calls=%d", calls)
	}
	if d := BusyDelay(1, time.Hour); d != busyMaxRetryAfter {
		t.Fatalf("Retry-After cap: %s", d)
	}
	if d := BusyDelay(1, 2*time.Second); d < 2*time.Second {
		t.Fatalf("Retry-After not honored: %s", d)
	}
}
