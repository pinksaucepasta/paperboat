//go:build darwin || linux

package localapi

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

type handoffServiceFake struct {
	diagnosticServiceFake
	mu    sync.Mutex
	got   [][]byte
	calls int
	err   error
	delay time.Duration
}

func (s *handoffServiceFake) AcceptReports(envelopes [][]byte) error {
	time.Sleep(s.delay)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return s.err
	}
	s.got = append(s.got, envelopes...)
	return nil
}

func (s *handoffServiceFake) accepted() (int, [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, append([][]byte(nil), s.got...)
}

func handoffServer(t *testing.T, service DiagnosticService, authorize ReadAuthorizer) string {
	t.Helper()
	socket := filepath.Join(localAPITestDir(t), "api.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), Diagnostics: service, AuthorizeDiagnostics: authorize})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitForSocket(t, socket)
	return socket
}

func allowAll(Peer) bool { return true }

func TestClientHandsOffReportsToTheDaemon(t *testing.T) {
	service := &handoffServiceFake{}
	socket := handoffServer(t, service, allowAll)
	client, err := NewClient(socket, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.HandOffReports(t.Context(), [][]byte{[]byte("first\n"), []byte("second\n")}); err != nil {
		t.Fatal(err)
	}
	if calls, got := service.accepted(); calls != 1 || len(got) != 2 || string(got[0]) != "first\n" || string(got[1]) != "second\n" {
		t.Fatalf("calls=%d got=%q", calls, got)
	}
}

// Whatever keeps the daemon from forwarding is an error the CLI answers by sending the reports itself.
func TestHandOffRefusedOrSlowOrUnsupportedIsAnError(t *testing.T) {
	for name, test := range map[string]struct {
		service DiagnosticService
		limit   time.Duration
	}{
		"daemon refuses":              {&handoffServiceFake{err: errorreport.ErrHandoffRefused}, time.Second},
		"daemon too slow":             {&handoffServiceFake{delay: time.Second}, ReportingHandoffTimeout + 300*time.Millisecond},
		"daemon without the hand-off": {&diagnosticServiceFake{}, time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			client, err := NewClient(handoffServer(t, test.service, allowAll), 100*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if err := client.HandOffReports(t.Context(), [][]byte{[]byte("x\n")}); err == nil {
				t.Fatal("hand-off reported success")
			}
			if elapsed := time.Since(start); elapsed > test.limit {
				t.Fatalf("hand-off took %v", elapsed)
			}
		})
	}
}

func TestHandOffOfTooMuchIsRefusedBeforeDialling(t *testing.T) {
	client, err := NewClient(filepath.Join(os.TempDir(), "pb-no-such-daemon.sock"), 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	tooBig := [][]byte{make([]byte, errorreport.MaxHandoffBytes+1)}
	tooMany := make([][]byte, errorreport.MaxHandoffEnvelopes+1)
	for i := range tooMany {
		tooMany[i] = []byte("x\n")
	}
	for name, envelopes := range map[string][][]byte{"bytes": tooBig, "envelopes": tooMany, "none": nil} {
		if err := client.HandOffReports(t.Context(), envelopes); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("%s: err=%v", name, err)
		}
	}
}

func rawHandoffPost(t *testing.T, socket, method, contentType string, body []byte) int {
	t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequest(method, "http://paperboat.local/v1/reporting-handoff", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		return 0 // the daemon may close the connection on a body it never reads
	}
	_ = response.Body.Close()
	return response.StatusCode
}

// The daemon takes a hand-off only from a peer allowed to read diagnostics, only as bounded strict JSON, and gives
// the sink nothing from a request it refused.
func TestHandOffRouteRejectsInvalidAndUnauthorizedRequests(t *testing.T) {
	service := &handoffServiceFake{}
	socket := handoffServer(t, service, allowAll)
	valid := `{"schema":"paperboat.reporting-handoff/v1","envelopes":["eAo="]}`
	huge := bytes.Repeat([]byte("A"), maxHandoffRequestBytes+1)
	tooMany := `{"schema":"paperboat.reporting-handoff/v1","envelopes":["eAo=","eAo=","eAo=","eAo=","eAo=","eAo=","eAo=","eAo=","eAo="]}`
	for name, test := range map[string]struct {
		method, contentType string
		body                []byte
		want                int
	}{
		"oversize body":      {http.MethodPost, "application/json", huge, http.StatusBadRequest},
		"wrong content type": {http.MethodPost, "text/plain", []byte(valid), http.StatusBadRequest},
		"no content type":    {http.MethodPost, "", []byte(valid), http.StatusBadRequest},
		"unknown field":      {http.MethodPost, "application/json", []byte(`{"schema":"paperboat.reporting-handoff/v1","envelopes":["eAo="],"dsn":"x"}`), http.StatusBadRequest},
		"wrong schema":       {http.MethodPost, "application/json", []byte(`{"schema":"v2","envelopes":["eAo="]}`), http.StatusBadRequest},
		"no envelopes":       {http.MethodPost, "application/json", []byte(`{"schema":"paperboat.reporting-handoff/v1","envelopes":[]}`), http.StatusBadRequest},
		"too many envelopes": {http.MethodPost, "application/json", []byte(tooMany), http.StatusBadRequest},
		"malformed":          {http.MethodPost, "application/json", []byte(`{"schema":`), http.StatusBadRequest},
		"trailing data":      {http.MethodPost, "application/json", []byte(valid + valid), http.StatusBadRequest},
		"empty body":         {http.MethodPost, "application/json", nil, http.StatusBadRequest},
		"get":                {http.MethodGet, "", nil, http.StatusMethodNotAllowed},
	} {
		if got := rawHandoffPost(t, socket, test.method, test.contentType, test.body); got != test.want && !(name == "oversize body" && got == 0) {
			t.Errorf("%s: status %d, want %d", name, got, test.want)
		}
	}
	if calls, _ := service.accepted(); calls != 0 {
		t.Fatalf("the sink received %d refused requests", calls)
	}
	if got := rawHandoffPost(t, socket, http.MethodPost, "application/json", []byte(valid)); got != http.StatusNoContent {
		t.Fatalf("valid request status %d", got)
	}

	denied := &handoffServiceFake{}
	deniedSocket := handoffServer(t, denied, func(Peer) bool { return false })
	if got := rawHandoffPost(t, deniedSocket, http.MethodPost, "application/json", []byte(valid)); got != http.StatusForbidden {
		t.Fatalf("unauthorized peer status %d", got)
	}
	if calls, _ := denied.accepted(); calls != 0 {
		t.Fatal("the sink received a hand-off from an unauthorized peer")
	}
}

// The route's body limit follows the envelope limit: a hand-off of the most the client may send is accepted.
func TestHandOffOfTheLargestAllowedSizeIsAccepted(t *testing.T) {
	service := &handoffServiceFake{}
	client, err := NewClient(handoffServer(t, service, allowAll), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	envelopes := make([][]byte, errorreport.MaxHandoffEnvelopes)
	for i := range envelopes {
		envelopes[i] = bytes.Repeat([]byte{0xff}, errorreport.MaxHandoffBytes/errorreport.MaxHandoffEnvelopes)
	}
	if err := client.HandOffReports(t.Context(), envelopes); err != nil {
		t.Fatal(err)
	}
	if calls, got := service.accepted(); calls != 1 || len(got) != len(envelopes) {
		t.Fatalf("calls=%d envelopes=%d", calls, len(got))
	}
}
