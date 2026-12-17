package httpaccess

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// 12-17: every machine's relay latency probe (a TCP connect and close) became a relay "http: TLS handshake error ...
// EOF" line, about 10,000 per relay in two hours. The filter drops what a peer caused and keeps the server's own lines.
func TestServerLogFilterDropsPeerCausedLines(t *testing.T) {
	var mu sync.Mutex
	var kept []string
	keep := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		kept = append(kept, fmt.Sprintf(format, args...))
	}
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ErrorLog = log.New(ServerLogFilter(keep), "", 0)
	server.StartTLS()
	defer server.Close()
	probe, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = probe.Close()
	time.Sleep(100 * time.Millisecond) // the server's handshake read ends with EOF and logs
	_ = server.Config.ErrorLog.Output(0, "http: Accept error: too many open files; retrying in 5ms")
	mu.Lock()
	defer mu.Unlock()
	if len(kept) != 1 || !strings.HasPrefix(kept[0], "http: Accept error") {
		t.Fatalf("kept %q, want only the server's own line", kept)
	}
}
