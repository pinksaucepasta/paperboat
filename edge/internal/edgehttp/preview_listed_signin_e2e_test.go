package edgehttp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
)

type countingRoundTripper struct {
	next  http.RoundTripper
	calls atomic.Int32
}

func (c *countingRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return c.next.RoundTrip(r)
}

// R7 c2 review: a listed public preview (sign-in marked, live public carrier, no public decision) answers an
// anonymous visitor with sign-in through the real gateway; neither the preview transport nor the origin behind the
// carrier is reached. Unmarked, the same anonymous request does reach the origin (the harness is live).
func TestListedPublicPreviewAnonymousVisitorGetsSignInNotOrigin(t *testing.T) {
	for _, marked := range []bool{true, false} {
		const host = "listed.preview.example.test"
		identity := testEdgePreviewIdentity(1, 1)
		server, client := testEdgePreviewCarrierPair(t, identity)
		registry, err := NewDataCarrierPreviewRegistry(DataCarrierPreviewRegistryConfig{BaseDomain: "preview.example.test", ProcessEpoch: "edge_epoch_1"})
		if err != nil {
			t.Fatal(err)
		}
		if err := registry.Attach(DataCarrierPreviewRoute{RouteID: "route_listed", Hostname: host, Kind: dataCarrierPreviewRouteKind, AccessMode: "public", EdgeProcessEpoch: "edge_epoch_1", Revision: 1, Server: server, PreviewID: "preview_listed", ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		var originHits atomic.Int32
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			for {
				stream, _, err := client.AcceptStream(ctx)
				if err != nil {
					return
				}
				go datacarrier.ServeHTTPStream(ctx, stream, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					originHits.Add(1)
					io.WriteString(w, "origin")
				}), 4096, time.Second)
			}
		}()
		inner, err := NewDataCarrierPreviewTransport(DataCarrierPreviewTransportConfig{Registry: registry, StreamOpenTimeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		transport := &countingRoundTripper{next: inner}
		_, decision := browserTestMatch()
		gateway, err := NewGatewayWithTransports(Config{
			PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
			MaxHeaderBytes: 4096, MaxBodyBytes: 4096,
			Routes:        NewCompositeRouteMatcher(NewPreviewCarrierRouteMatcher(registry)),
			BrowserAccess: &BrowserAccess{Authority: &browserAuthorityTest{decision: decision}},
			PreviewSignIn: func(h string) bool { return marked && h == host },
		}, "127.0.0.1:1", transport, nil)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)
		request.Host, request.RemoteAddr = host, "198.51.100.7:4000"
		request.Header.Set("Sec-Fetch-Mode", "navigate")
		request.Header.Set("Sec-Fetch-Dest", "document")
		request.Header.Set("Sec-Fetch-Site", "none")
		response := httptest.NewRecorder()
		gateway.ServeHTTP(response, request)
		if marked {
			if response.Code != http.StatusSeeOther || !strings.HasPrefix(response.Header().Get("Location"), testLoginOrigin) {
				t.Fatalf("anonymous visitor of a listed preview: %d %q %q, want a sign-in redirect", response.Code, response.Header().Get("Location"), response.Body.String())
			}
			if transport.calls.Load() != 0 || originHits.Load() != 0 {
				t.Fatalf("anonymous visitor reached the carrier: transport %d origin %d", transport.calls.Load(), originHits.Load())
			}
		} else if response.Code != http.StatusOK || originHits.Load() != 1 {
			t.Fatalf("unmarked public preview: %d origin %d %q", response.Code, originHits.Load(), response.Body.String())
		}
		cancel()
		registry.Close()
		server.Close()
		client.Close()
	}
}
