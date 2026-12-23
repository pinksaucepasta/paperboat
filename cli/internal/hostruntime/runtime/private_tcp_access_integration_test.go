package runtime

import (
	"net/http"
	"testing"
)

type privateTCPAccessHandlerProvider struct{ handler http.Handler }

func (p privateTCPAccessHandlerProvider) PrivateTCPAccess() http.Handler { return p.handler }

func TestLeasePrivateTCPAccessHandlerRequiresExplicitStableProvider(t *testing.T) {
	want := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if got := leasePrivateTCPAccessHandler(privateTCPAccessHandlerProvider{handler: want}); got == nil {
		t.Fatal("expected stable private TCP handler")
	}
	if got := leasePrivateTCPAccessHandler(struct{}{}); got != nil {
		t.Fatalf("unexpected handler: %#v", got)
	}
	if got := leasePrivateTCPAccessHandler(privateTCPAccessHandlerProvider{}); got != nil {
		t.Fatalf("unexpected nil provider handler: %#v", got)
	}
}
