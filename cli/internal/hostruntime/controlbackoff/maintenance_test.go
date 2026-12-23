package controlbackoff

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

const maintenanceBody = `{"error":{"code":"maintenance","message":"x","details":{"text":"New machines."}}}`

// maintainedServer is a control plane that is in maintenance, down or serving.
type maintainedServer struct {
	mu    sync.Mutex
	state string
	paths []string
}

func (s *maintainedServer) set(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state, s.paths = state, nil
}

func (s *maintainedServer) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paths
}

func (s *maintainedServer) RoundTrip(request *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = append(s.paths, request.URL.Path)
	switch s.state {
	case "maintenance":
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"90"}}, Body: io.NopCloser(strings.NewReader(maintenanceBody))}, nil
	case "down":
		return nil, errors.New("connection refused")
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
}

func TestMaintenanceHoldsEveryRequestAndAsksOnceAtATime(t *testing.T) {
	var clockMu sync.Mutex
	clock := time.Unix(1_000_000, 0)
	advance := func(d time.Duration) { clockMu.Lock(); clock = clock.Add(d); clockMu.Unlock() }
	server := &maintainedServer{state: "maintenance"}
	transport := &Transport{Base: server, Host: "control.example.test", Jitter: func() float64 { return 1 },
		Now: func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return clock }}
	send := func(path string) int {
		t.Helper()
		request, _ := http.NewRequest(http.MethodPost, "https://control.example.test"+path, strings.NewReader("{}"))
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		body, _ := io.ReadAll(response.Body)
		if response.StatusCode == http.StatusServiceUnavailable && (string(body) != maintenanceBody || response.Header.Get("Retry-After") == "") {
			t.Fatalf("%s: the refusal lost its body or Retry-After: %q %v", path, body, response.Header)
		}
		return response.StatusCode
	}
	// together sends twenty requests at once, as the loops of a computer do.
	together := func(want int) {
		t.Helper()
		var wait sync.WaitGroup
		for range 20 {
			wait.Go(func() {
				if got := send("/v1/x"); got != want {
					t.Errorf("answered %d, want %d", got, want)
				}
			})
		}
		wait.Wait()
	}
	person := func() error { return transport.Maintenance(t.Context()) }

	if err := person(); err != nil || len(server.seen()) != 0 {
		t.Fatalf("asked before any answer said maintenance: %v %v", err, server.seen())
	}
	send("/v1/x")
	together(http.StatusServiceUnavailable)
	if got := server.seen(); len(got) != 1 {
		t.Fatalf("requests during the wait: %v", got)
	}
	// What an update of this computer reads is served during maintenance.
	if send("/tuf/timestamp.json"); len(server.seen()) != 2 {
		t.Fatal("an update file was held back")
	}
	// A person's request asks at once, and reads the operator's text.
	advance(askAgain)
	var refused *api.APIError
	if err := person(); !errors.As(err, &refused) || refused.Code != "maintenance" || !strings.HasSuffix(refused.Error(), "New machines.") || api.Unreachable(err) {
		t.Fatalf("a person's request: %v", err)
	}
	if got := server.seen(); len(got) != 3 || got[2] != maintenanceProbe {
		t.Fatalf("a person's request asked %v", got)
	}
	// The server is stopped while maintenance is on: that does not say that maintenance is over.
	server.set("down")
	advance(2 * time.Minute)
	together(http.StatusServiceUnavailable)
	if got := server.seen(); len(got) != 1 || person() == nil {
		t.Fatalf("a dead server ended maintenance or was asked more than once: %v", got)
	}
	// It is over: one question, then everything goes out.
	server.set("serving")
	advance(2 * time.Minute)
	together(http.StatusOK)
	if got := server.seen(); len(got) != 21 || got[0] != maintenanceProbe {
		t.Fatalf("the return: %v", got)
	}
	// A person notices the end before the next turn.
	server.set("maintenance")
	send("/v1/x")
	server.set("serving")
	advance(askAgain)
	if err := person(); err != nil || send("/v1/x") != http.StatusOK {
		t.Fatalf("maintenance is over: %v", err)
	}
}
