package edgehttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"

	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// A visitor or machine that closes its connection, and a local app that does not answer, are no fault of the edge: the tunnel's
// journal has them, and no error event. A failure of the edge's own beside them is still one.
func TestPeerFailuresAreNoErrorEvent(t *testing.T) {
	producer, _, _ := newTestRequestTelemetry(t)
	proxied := func(trip telemetryRoundTripFunc) {
		target, _ := url.Parse("http://origin.invalid")
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.Transport = producer.RoundTripper(trip)
		proxy.ErrorHandler = func(writer http.ResponseWriter, _ *http.Request, _ error) { writer.WriteHeader(http.StatusBadGateway) }
		producer.Handler(proxy).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://private.example.test/", nil))
	}
	failing := func(err error) telemetryRoundTripFunc {
		return func(*http.Request) (*http.Response, error) { return nil, err }
	}
	quiet := reportedBy(t, func() {
		// The machine reset the stream before it answered.
		proxied(failing(errors.Join(ErrDataCarrierRouteTransport, errors.Join(&yamux.StreamError{Remote: true}, io.ErrUnexpectedEOF))))
		proxied(failing(errors.Join(ErrRuntimeRouteTransport, errors.Join(yamux.ErrStreamReset, &runtimeRouteResponseHeaderTimeoutError{}))))
		proxied(failing(ErrDataCarrierRouteUnavailable))
		proxied(failing(&net.OpError{Op: "write", Err: net.ErrClosed}))
		// The machine answers for an app that gave none.
		proxied(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{http.CanonicalHeaderKey(connectorprotocol.OriginFailureHeader): {"refused"}}, Body: http.NoBody}, nil
		})
		// The visitor's connection is gone while the answer is written.
		lifecycle := producer.startRequest(context.Background(), RequestInfo{}, "http", false)
		lifecycle.finishWith(net.ErrClosed)
	})
	if len(quiet) != 0 {
		t.Fatalf("the other side's doing was reported: %+v", quiet)
	}
	own := reportedBy(t, func() {
		proxied(failing(errors.Join(ErrDataCarrierRouteTransport, errors.Join(yamux.ErrStreamReset, errors.New("malformed HTTP response")))))
	})
	if len(own) != 1 {
		t.Fatalf("a failure of the edge's own: %+v", own)
	}
}
