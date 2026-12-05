package preview

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"
)

// X-43: the idle origin probe must reach an app on either loopback family when
// the preview target says localhost, like visitor traffic does. Through the
// system resolver a host whose /etc/hosts maps localhost to 127.0.0.1 only
// reported an app on ::1 alone as origin_unavailable.
func TestProbePreviewOriginLoopbackFamilies(t *testing.T) {
	cases := []struct{ listen, host string }{
		{"127.0.0.1:0", "localhost"},
		{"[::1]:0", "localhost"},
		{"127.0.0.1:0", "127.0.0.1"},
		{"[::1]:0", "::1"},
	}
	for _, c := range cases {
		listener, err := net.Listen("tcp", c.listen)
		if err != nil {
			t.Skipf("%s unavailable: %v", c.listen, err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		address := net.JoinHostPort(c.host, strconv.Itoa(port))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := probePreviewOrigin(ctx, "tcp", address, 3*time.Second); err != nil {
			t.Errorf("listen %s, probe %s: %v", c.listen, address, err)
		}
		cancel()
		_ = listener.Close()
		// Nothing listens any more: the probe reports the origin down. Probe the closed family's literal address:
		// through localhost the other family's same port number may belong to another package's test listener.
		address = listener.Addr().String()
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		if err := probePreviewOrigin(ctx, "tcp", address, 3*time.Second); err == nil {
			t.Errorf("closed %s, probe %s: no error", c.listen, address)
		}
		cancel()
	}
}
