package control

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// P-02 (us-west-1 2026-12-08): the edge's control transport kept 2 idle connections, so after every burst of
// overlapping control requests it closed the rest and dialed again (~32 new TLS connections a minute to the API from
// us-west-1); a sign-in redeem then waited for a fresh transatlantic handshake. A burst's connections now serve the next.
func TestControlTransportKeepsABurstsConnectionsWarm(t *testing.T) {
	var fresh atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(30 * time.Millisecond) // the burst's requests overlap
		w.WriteHeader(http.StatusNoContent)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			fresh.Add(1)
		}
	}
	server.StartTLS()
	defer server.Close()
	trusted := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Credential: testControlCredential, Timeout: 10 * time.Second, TLS: trusted})
	if err != nil {
		t.Fatal(err)
	}
	const burst = 16
	round := func() {
		var wg sync.WaitGroup
		for range burst {
			wg.Add(1)
			go func() {
				defer wg.Done()
				request, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+"/v1/test", nil)
				response, err := client.client.Do(request)
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
			}()
		}
		wg.Wait()
	}
	round()
	first := fresh.Load()
	if first < 2 || first > burst {
		t.Fatalf("first burst opened %d connections", first)
	}
	round()
	round()
	if again := fresh.Load() - first; again > 0 {
		t.Fatalf("later bursts dialed %d new connections after the first opened %d: idle connections were dropped", again, first)
	}
}

func TestControlTransportSettings(t *testing.T) {
	transport := controlTransport(&tls.Config{MinVersion: tls.VersionTLS13}, nil)
	if transport.MaxIdleConnsPerHost < 32 || transport.IdleConnTimeout <= 0 || transport.IdleConnTimeout >= 5*time.Minute || transport.TLSClientConfig == nil {
		t.Fatalf("idle per host=%d idle timeout=%v", transport.MaxIdleConnsPerHost, transport.IdleConnTimeout)
	}
}
