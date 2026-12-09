package bandwidth

import (
	"net"
	"testing"
)

type benchConn struct{ net.Conn }

func (benchConn) Read(p []byte) (int, error)  { return len(p), nil }
func (benchConn) Write(p []byte) (int, error) { return len(p), nil }

// BenchmarkMeteredConnReadWrite is the per-I/O cost of a metered stream: the usage counter plus the flow's atomic.
// Self-contained and using only fields main also has, so the same file runs on both for a benchstat comparison.
func BenchmarkMeteredConnReadWrite(b *testing.B) {
	r := newTestRecorder(b, &testSink{})
	conn := r.Wrap(benchConn{}, Binding{AccessSessionID: "access", StreamID: "stream", Consumer: "terminal"}, func(string) Path { return Path{Mode: "direct"} })
	buffer := make([]byte, 4096)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = conn.Read(buffer)
		_, _ = conn.Write(buffer)
	}
}
