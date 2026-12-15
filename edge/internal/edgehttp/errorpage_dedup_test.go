package edgehttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// failingHolder names a peer for every name, and the peer never takes the visitor.
type failingHolder struct{}

func (failingHolder) Holders(string) []string { return []string{"peer"} }
func (failingHolder) Forward(context.Context, net.Conn, string) error {
	return &forward.Failure{Stage: forward.StageOpen, Err: forward.ErrUnavailable}
}

// pageReports records the error page reports whose call sites contain site.
func pageReports(t *testing.T, site string) func() []string {
	var mu sync.Mutex
	var refs []string
	SetErrorPageReporter(func(ctx context.Context, sites string, _ error) {
		if strings.Contains(sites, site) {
			mu.Lock()
			refs = append(refs, reporting.SupportReference(ctx))
			mu.Unlock()
		}
	})
	t.Cleanup(func() { errorPageReport.Store(nil) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), refs...)
	}
}

// A forward no peer took is one failure: the visitor's 503 page is its one event, under the reference on that page;
// the listener does not report the forward_open failure again.
func TestFailedForwardIsOneEventUnderThePagesReference(t *testing.T) {
	reports := pageReports(t, "forward_dispatch.go")
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	var mu sync.Mutex
	var observed []string
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return false }, "", nil, nil, func(_ context.Context, phase string, _ error) {
		mu.Lock()
		observed = append(observed, phase)
		mu.Unlock()
	})
	shared.ServeUnknownNamesWithPage(serverTLS)
	shared.SetForwarding(ForwardHooks{Forwarder: failingHolder{}})
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	client := &http.Client{Timeout: exchangeBudget, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
	}}}
	response, err := client.Get("https://" + match.Host + "/")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", response.StatusCode)
	}
	ref := response.Header.Get(referenceHeader)
	if got := reports(); len(got) != 1 || got[0] != ref {
		t.Fatalf("page reports %v, want one under the page's reference %q", got, ref)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, phase := range observed {
		if phase == forward.StageOpen || phase == forward.StageDial {
			t.Fatalf("the forward failure was reported again by the listener (%s)", phase)
		}
	}
}

// Lazy activation that is not configured is reported once, by activateLazy: its 503 page is not a second event. A
// lazy failure nothing reported still is.
func TestLazyActivationFailureIsOneEvent(t *testing.T) {
	reports := pageReports(t, "errorpage_dedup_test.go")
	reported := 0
	access := &BrowserAccess{OnFailure: func(context.Context, error) { reported++ }}
	request := httptest.NewRequest(http.MethodGet, "https://name.example.test/", nil)
	err := access.activateLazy(context.Background(), "name.example.test", "token", false)
	if reported != 1 || !errors.Is(err, control.ErrControlUnavailable) {
		t.Fatalf("activateLazy: reported %d, err %v", reported, err)
	}
	w := httptest.NewRecorder()
	lazyActivationError(w, request, err)
	if w.Code != http.StatusServiceUnavailable || len(reports()) != 0 {
		t.Fatalf("status %d, page reports %d: want 503 and none", w.Code, len(reports()))
	}
	lazyActivationError(httptest.NewRecorder(), request, control.ErrControlUnavailable)
	if got := len(reports()); got != 1 {
		t.Fatalf("an unreported lazy failure: %d page reports, want 1", got)
	}
}
