package tunnelcert

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/miekg/dns"
)

type testSecretSource struct {
	value []byte
}

func (s testSecretSource) Resolve(context.Context, string) ([]byte, error) {
	return append([]byte(nil), s.value...), nil
}

type testTXTResolver struct {
	mu     sync.Mutex
	values [][]string
}

func (r *testTXTResolver) LookupTXT(context.Context, string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.values) == 0 {
		return nil, nil
	}
	value := r.values[0]
	if len(r.values) > 1 {
		r.values = r.values[1:]
	}
	return value, nil
}

type failingTXTResolver struct{ err error }

func (r failingTXTResolver) LookupTXT(context.Context, string) ([]string, error) {
	return nil, r.err
}

type waitingTXTResolver struct{ started chan struct{} }

func (r waitingTXTResolver) LookupTXT(ctx context.Context, _ string) ([]string, error) {
	r.started <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestDNSRecordsWaitPreservesFinalLookupCause(t *testing.T) {
	lookupCause := errors.New("private DNS resolver diagnostic")
	provider := &DNSRecords{resolver: failingTXTResolver{err: lookupCause}, propagationWait: 5 * time.Millisecond, pollInterval: time.Millisecond}
	err := provider.Wait(context.Background(), DNS01Record{Domain: "preview.example.test", Name: "_acme-challenge.preview.example.test", Value: "value", TTL: time.Minute, ProviderID: "record_123"})
	if err == nil || !errors.Is(err, ErrDNSChallengePending) || !errors.Is(err, lookupCause) {
		t.Fatalf("Wait error=%v, want pending plus the final resolver cause", err)
	}
	if strings.Contains(err.Error(), lookupCause.Error()) {
		t.Fatalf("Wait exposed resolver detail: %v", err)
	}

	provider = &DNSRecords{resolver: failingTXTResolver{err: &net.DNSError{
		Err: "private resolver response", Name: "_acme-challenge.preview.example.test", IsNotFound: true, UnwrapErr: syscall.EIO,
	}}, propagationWait: 5 * time.Millisecond, pollInterval: time.Millisecond}
	err = provider.Wait(context.Background(), DNS01Record{Domain: "preview.example.test", Name: "_acme-challenge.preview.example.test", Value: "value", TTL: time.Minute, ProviderID: "record_123"})
	if err == nil || !errors.Is(err, ErrDNSChallengePending) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("Wait error=%v, want pending plus independent NXDOMAIN cause", err)
	}
	if strings.Contains(err.Error(), "private resolver response") {
		t.Fatalf("Wait exposed private NXDOMAIN detail: %v", err)
	}
}

func TestDNSRecordsWaitKeepsOrdinaryPropagationPendingExpected(t *testing.T) {
	tests := []struct {
		name     string
		resolver TXTResolver
	}{
		{name: "no TXT answer", resolver: &testTXTResolver{}},
		{name: "pure NXDOMAIN", resolver: failingTXTResolver{err: &net.DNSError{Err: "no such host", Name: "_acme-challenge.preview.example.test", IsNotFound: true}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			provider := &DNSRecords{resolver: test.resolver, propagationWait: 5 * time.Millisecond, pollInterval: time.Millisecond}
			err := provider.Wait(context.Background(), DNS01Record{Domain: "preview.example.test", Name: "_acme-challenge.preview.example.test", Value: "value", TTL: time.Minute, ProviderID: "record_123"})
			if err != ErrDNSChallengePending {
				t.Fatalf("Wait error=%v, want direct pending deferral", err)
			}
		})
	}
}

func TestDNSRecordsWaitPreservesParentCancellationCause(t *testing.T) {
	parentCause := errors.New("private parent cancellation diagnostic")
	resolver := waitingTXTResolver{started: make(chan struct{}, 1)}
	provider := &DNSRecords{resolver: resolver, propagationWait: time.Second, pollInterval: time.Second}
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- provider.Wait(ctx, DNS01Record{Domain: "preview.example.test", Name: "_acme-challenge.preview.example.test", Value: "value", TTL: time.Minute, ProviderID: "record_123"})
	}()
	<-resolver.started
	cancel(parentCause)
	result := <-done
	if !errors.Is(result, context.Canceled) || !errors.Is(result, parentCause) {
		t.Fatalf("Wait error=%v, want parent cancellation and its cause", result)
	}
	if strings.Contains(result.Error(), parentCause.Error()) {
		t.Fatalf("Wait exposed parent cancellation detail: %v", result)
	}
}

func TestDNSCAAInspectorUsesClosestPolicyAndWildcardTag(t *testing.T) {
	queryer := &testCAAQueryer{answers: map[string][]*dns.CAA{
		"_example.test.": {{Hdr: dns.RR_Header{Name: "_example.test.", Rrtype: dns.TypeCAA, Class: dns.ClassINET}, Tag: "issue", Value: "other-ca.example"}},
		"example.test.":  {{Hdr: dns.RR_Header{Name: "example.test.", Rrtype: dns.TypeCAA, Class: dns.ClassINET}, Tag: "issue", Value: "letsencrypt.org"}, {Hdr: dns.RR_Header{Name: "example.test.", Rrtype: dns.TypeCAA, Class: dns.ClassINET}, Tag: "issuewild", Value: "other-ca.example"}},
	}}
	inspector, err := NewDNSCAAInspector(DNSCAAInspectorConfig{Server: "127.0.0.1:53", Queryer: queryer, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := inspector.Check(context.Background(), "www.example.test", "letsencrypt.org")
	if err != nil || ordinary.State != "ready" {
		t.Fatalf("ordinary=%+v err=%v", ordinary, err)
	}
	wildcard, err := inspector.Check(context.Background(), "*.example.test", "letsencrypt.org")
	// The policy result is intentionally a typed state rather than a Go
	// error, so callers can expose a stable CAA diagnostic.
	if err != nil || wildcard.State != "blocked" {
		t.Fatalf("wildcard=%+v err=%v", wildcard, err)
	}
}

func TestDNSCAAInspectorAllowsUnrestrictedAndHonorsCriticalPolicies(t *testing.T) {
	tests := []struct {
		name       string
		records    []*dns.CAA
		hostname   string
		wantState  string
		wantReason string
	}{
		{name: "iodef only ordinary", records: []*dns.CAA{{Tag: "iodef", Value: "mailto:security@example.test"}}, hostname: "www.example.test", wantState: "ready"},
		{name: "iodef only wildcard", records: []*dns.CAA{{Tag: "iodef", Value: "mailto:security@example.test"}}, hostname: "*.example.test", wantState: "ready"},
		{name: "wildcard falls back to issue", records: []*dns.CAA{{Tag: "issue", Value: "letsencrypt.org"}}, hostname: "*.example.test", wantState: "ready"},
		{name: "wildcard issuewild wins", records: []*dns.CAA{{Tag: "issue", Value: "letsencrypt.org"}, {Tag: "issuewild", Value: "other-ca.example"}}, hostname: "*.example.test", wantState: "blocked", wantReason: "caa_issuer_not_authorized"},
		{name: "empty issue denies", records: []*dns.CAA{{Tag: "issue", Value: "; accounturi=https://example.test"}}, hostname: "www.example.test", wantState: "blocked", wantReason: "caa_issuance_forbidden"},
		{name: "unknown noncritical ignored", records: []*dns.CAA{{Flag: 0, Tag: "accounturi", Value: "opaque"}}, hostname: "www.example.test", wantState: "ready"},
		{name: "unknown critical blocks", records: []*dns.CAA{{Flag: 128, Tag: "accounturi", Value: "opaque"}}, hostname: "www.example.test", wantState: "blocked", wantReason: "caa_unsupported_critical_tag"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			queryer := &testCAAQueryer{answers: map[string][]*dns.CAA{"example.test.": test.records}}
			inspector, err := NewDNSCAAInspector(DNSCAAInspectorConfig{Server: "127.0.0.1:53", Queryer: queryer, Timeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			result, err := inspector.Check(context.Background(), test.hostname, "letsencrypt.org")
			if err != nil || result.State != test.wantState || result.FailureCode != test.wantReason {
				t.Fatalf("result=%+v err=%v, want state=%s reason=%s", result, err, test.wantState, test.wantReason)
			}
		})
	}
}

func TestDNSCAAInspectorRetainsResolverCauseWithoutExposingItsText(t *testing.T) {
	cause := errors.New("private resolver endpoint detail")
	inspector, err := NewDNSCAAInspector(DNSCAAInspectorConfig{Server: "127.0.0.1:53", Queryer: &testCAAQueryer{err: cause}, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = inspector.Check(context.Background(), "app.example.test", "letsencrypt.org")
	if err == nil || !errors.Is(err, ErrCAAUnavailable) || !errors.Is(err, cause) {
		t.Fatalf("CAA lookup error=%v, want unavailable plus original resolver cause", err)
	}
	if strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("CAA lookup exposed resolver details: %v", err)
	}
}

type testCAAQueryer struct {
	answers map[string][]*dns.CAA
	err     error
}

func (q *testCAAQueryer) ExchangeContext(_ context.Context, request *dns.Msg, _ string) (*dns.Msg, time.Duration, error) {
	if q.err != nil {
		return nil, 0, q.err
	}
	name := request.Question[0].Name
	answers, ok := q.answers[name]
	if !ok {
		return &dns.Msg{MsgHdr: dns.MsgHdr{Rcode: dns.RcodeNameError}}, 0, nil
	}
	message := new(dns.Msg)
	message.SetReply(request)
	for _, answer := range answers {
		message.Answer = append(message.Answer, answer)
	}
	return message, 0, nil
}

type providerRoundTripper func(*http.Request) (*http.Response, error)

func (f providerRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

type providerTestBody struct {
	reader   io.Reader
	closeErr error
}

func (b *providerTestBody) Read(data []byte) (int, error) { return b.reader.Read(data) }
func (b *providerTestBody) Close() error                  { return b.closeErr }
