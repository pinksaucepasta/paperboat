package mcpgateway

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type calls struct {
	mu   sync.Mutex
	list []Call
}

func (c *calls) Record(call Call) { c.mu.Lock(); c.list = append(c.list, call); c.mu.Unlock() }
func (c *calls) all() []Call      { c.mu.Lock(); defer c.mu.Unlock(); return append([]Call(nil), c.list...) }

func toolCall(name string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":{"secret":"s3"}}}`
}

func TestGateRecordsAllowedAndRefusedCallsWithoutArguments(t *testing.T) {
	rec := &calls{}
	policy := Policy{ServerID: "mcp1", AllowedTools: []string{"read"}}
	ok := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(toolCall("read")))
	if refusal, err := Gate(ok, policy, "user1", rec); err != nil || refusal != nil {
		t.Fatalf("allowed call refused: %s %v", refusal, err)
	}
	if body, _ := io.ReadAll(ok.Body); !strings.Contains(string(body), `"read"`) {
		t.Fatalf("forwarded body %s", body)
	}
	denied := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(toolCall("delete")))
	refusal, err := Gate(denied, policy, "user1", rec)
	if err != nil || refusal == nil {
		t.Fatalf("denied call forwarded: %v", err)
	}
	got := rec.all()
	if len(got) != 2 || !got[0].Allowed || got[0].Tool != "read" || got[1].Allowed || got[1].Tool != "delete" ||
		got[1].ServerID != "mcp1" || got[1].Principal != "user1" || got[1].At.IsZero() {
		t.Fatalf("recorded %+v", got)
	}
}

func TestGatePassesBodylessStreamAndSessionRequestsAndRefusesUpgrades(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		r := httptest.NewRequest(method, "/mcp", nil)
		if refusal, err := Gate(r, Policy{AllowedTools: []string{}}, "u", nil); err != nil || refusal != nil {
			t.Fatalf("%s refused: %s %v", method, refusal, err)
		}
	}
	withBody := httptest.NewRequest(http.MethodGet, "/mcp", strings.NewReader(toolCall("x")))
	if refusal, _ := Gate(withBody, Policy{}, "u", nil); refusal == nil {
		t.Fatal("GET with a body forwarded unchecked")
	}
	upgrade := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	upgrade.Header.Set("Connection", "Upgrade")
	upgrade.Header.Set("Upgrade", "websocket")
	if refusal, _ := Gate(upgrade, Policy{}, "u", nil); refusal == nil {
		t.Fatal("upgrade forwarded")
	}
}

func TestServeForwardsOnlyAllowedCallsToTheOrigin(t *testing.T) {
	var reached []string
	var mu sync.Mutex
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reached = append(reached, string(body))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer origin.Close()
	address := strings.TrimPrefix(origin.URL, "http://")
	var dialer net.Dialer
	rec := &calls{}
	var revoked atomic.Bool
	policy := func() (Policy, bool) {
		return Policy{ServerID: "mcp1", AllowedTools: []string{"read"}}, !revoked.Load()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, err := GatedDial(dialer.DialContext, func(context.Context, string) (func() (Policy, bool), string, bool) {
		return policy, "user1", true
	}, rec)(ctx, "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	reader := bufio.NewReader(conn)
	send := func(tool string) *http.Response {
		t.Helper()
		body := toolCall(tool)
		request, _ := http.NewRequest(http.MethodPost, "http://"+address+"/mcp", strings.NewReader(body))
		if err := request.Write(conn); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(reader, request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(response.Body)
		_ = response.Body.Close()
		return response
	}
	if r := send("read"); r.StatusCode != http.StatusOK {
		t.Fatalf("allowed call status %d", r.StatusCode)
	}
	if r := send("delete"); r.StatusCode != http.StatusOK {
		t.Fatalf("refusal status %d", r.StatusCode)
	}
	revoked.Store(true)
	if r := send("read"); r.StatusCode != http.StatusForbidden {
		t.Fatalf("revoked connection status %d", r.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reached) != 1 || !strings.Contains(reached[0], `"read"`) {
		t.Fatalf("origin received %q", reached)
	}
	if got := rec.all(); len(got) != 2 || !got[0].Allowed || got[1].Allowed {
		t.Fatalf("recorded %+v", got)
	}
}

func TestGatedDialLeavesOtherPortsAlone(t *testing.T) {
	want := errDial{}
	_, err := GatedDial(func(context.Context, string, string) (net.Conn, error) { return nil, want },
		func(context.Context, string) (func() (Policy, bool), string, bool) { return nil, "", false }, nil)(context.Background(), "tcp", "127.0.0.1:1")
	if err != want {
		t.Fatalf("ungated dial err %v", err)
	}
}

type errDial struct{}

func (errDial) Error() string { return "dial" }
