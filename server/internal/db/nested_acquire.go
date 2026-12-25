package db

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

// nestedAcquires fails a test when the code under it takes a second connection from the request pool on a goroutine that
// holds one. When as many requests hold one as the pool has, each waits for another until its acquire bound ends, and the
// whole pool stands still. A test's own connection (its caller is a _test.go file) counts for nothing: it stands for
// another request. Not seen: a second connection taken on another goroutine, and the direct pool.
type nestedAcquires struct {
	mu   sync.Mutex
	held map[*pgx.Conn]heldConn
}

type heldConn struct{ goroutine, stack string }

// manyConnectionsKey marks the one caller that holds several on purpose (WarmPool, alone on a fresh pool).
type manyConnectionsKey struct{}

// nestedFailed ends the test binary: a panic leaves the held connection open, and closing the store then waits for it
// forever; an error can be swallowed by the code under test.
var nestedFailed = func(message string) {
	fmt.Fprintln(os.Stderr, "FAIL: "+message)
	os.Exit(1)
}

func newNestedAcquires() *nestedAcquires {
	if !testing.Testing() {
		return nil
	}
	return &nestedAcquires{held: map[*pgx.Conn]heldConn{}}
}

func (n *nestedAcquires) starting(ctx context.Context) {
	if n == nil || ctx.Value(manyConnectionsKey{}) != nil {
		return
	}
	id := goroutineID()
	n.mu.Lock()
	var holder string
	for _, h := range n.held {
		if h.goroutine == id {
			holder = h.stack
		}
	}
	n.mu.Unlock()
	if holder != "" {
		nestedFailed(fmt.Sprintf("a second connection is taken from the pool while this goroutine holds one: run the query on the held connection or transaction, or before it\nheld since:\n%s\ntaken at:\n%s", holder, callers()))
	}
}

func (n *nestedAcquires) acquired(conn *pgx.Conn) {
	if n == nil || conn == nil {
		return
	}
	stack := callers()
	if first, _, _ := strings.Cut(stack, "\n"); strings.Contains(first, "_test.go:") {
		return
	}
	n.mu.Lock()
	n.held[conn] = heldConn{goroutineID(), stack}
	n.mu.Unlock()
}

func (n *nestedAcquires) released(conn *pgx.Conn) {
	if n == nil {
		return
	}
	n.mu.Lock()
	delete(n.held, conn)
	n.mu.Unlock()
}

func goroutineID() string {
	buf := make([]byte, 64)
	id, _, _ := bytes.Cut(buf[:runtime.Stack(buf, false)], []byte(" ["))
	return string(id)
}

// callers is the server's own part of the stack, without this package, innermost first.
func callers() string {
	pc := make([]uintptr, 64)
	frames := runtime.CallersFrames(pc[:runtime.Callers(3, pc)])
	var out strings.Builder
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, "/paperboat/server/") && (!strings.Contains(frame.Function, "/server/internal/db.") || strings.HasSuffix(frame.File, "_test.go")) {
			fmt.Fprintf(&out, "%s %s:%d\n", frame.Function[strings.LastIndex(frame.Function, "/")+1:], frame.File[strings.LastIndex(frame.File, "/")+1:], frame.Line)
		}
		if !more {
			return out.String()
		}
	}
}
