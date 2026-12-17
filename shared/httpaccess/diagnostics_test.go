package httpaccess

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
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
	errorLog := log.New(ServerLogFilter(keep), "", 0)
	// The lines net/http writes for a TCP connect and close, and for its own accept failure.
	_ = errorLog.Output(0, "http: TLS handshake error from 192.0.2.1:41234: EOF")
	_ = errorLog.Output(0, "http2: server: error reading preface from client 192.0.2.1:41234: unexpected EOF")
	_ = errorLog.Output(0, "http: Accept error: too many open files; retrying in 5ms")
	mu.Lock()
	defer mu.Unlock()
	if len(kept) != 1 || !strings.HasPrefix(kept[0], "http: Accept error") {
		t.Fatalf("kept %q, want only the server's own line", kept)
	}
}
