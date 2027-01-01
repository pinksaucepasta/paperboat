package edgehttp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"

	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func TestErrorPagesForAnAppThatDoesNotAnswerAreNoEvent(t *testing.T) {
	reported := 0
	SetErrorPageReporter(func(context.Context, string, error) { reported++ })
	defer errorPageReport.Store(nil)
	proxied := func(err error) {
		target, _ := url.Parse("http://origin.invalid")
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.Transport = telemetryRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, err })
		configureProxyDiagnostics(proxy, nil)
		proxy.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://private.example.test/", nil))
	}
	request := httptest.NewRequest(http.MethodGet, "http://private.example.test/", nil)
	proxied(originFailure(connectorprotocol.OriginRefused))
	proxied(ErrRuntimeRouteResponseHeaderTimeout)
	proxied(yamux.ErrStreamReset)
	lazyActivationError(httptest.NewRecorder(), request, control.ErrLazyOriginUnavailable)
	lazyActivationError(httptest.NewRecorder(), request, control.ErrLazyActivationTimeout)
	if reported != 0 {
		t.Fatalf("%d pages of an unanswering app were reported", reported)
	}
	proxied(ErrDataCarrierRouteUnavailable)
	proxied(io.ErrShortBuffer) // the edge's own
	if reported != 2 {
		t.Fatalf("%d of 2 pages were reported", reported)
	}
}
