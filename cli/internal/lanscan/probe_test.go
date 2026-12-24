package lanscan

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func testProber(dns map[string][]string, dial func(ctx context.Context, address string) (net.Conn, error)) Prober {
	return Prober{
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			var addrs []netip.Addr
			for _, text := range dns[host] {
				addrs = append(addrs, netip.MustParseAddr(text))
			}
			return addrs, nil
		},
		Interfaces: func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24")}, nil },
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			if network != "tcp" {
				return nil, errors.New("no UDP here")
			}
			return dial(ctx, address)
		},
	}
}

func openConn() net.Conn {
	client, peer := net.Pipe()
	_ = peer.Close()
	return client
}

func TestProbeReportsOpenPortsOfOneHostOnly(t *testing.T) {
	var mu sync.Mutex
	var dialed []string
	prober := testProber(map[string][]string{"nas.example.test": {"192.168.1.20"}}, func(_ context.Context, address string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, address)
		mu.Unlock()
		if address == "192.168.1.20:22" || address == "192.168.1.20:445" {
			return openConn(), nil
		}
		return nil, errors.New("refused")
	})
	open, _, err := prober.Probe(context.Background(), "nas.example.test")
	if err != nil || !slices.Equal(open, []int{22, 445}) {
		t.Fatalf("open=%v err=%v", open, err)
	}
	if len(dialed) != len(ProbePorts) {
		t.Fatalf("dialed %d addresses, want %d", len(dialed), len(ProbePorts))
	}
	for _, address := range dialed {
		if !strings.HasPrefix(address, "192.168.1.20:") {
			t.Fatalf("dialed %s, outside the one published host", address)
		}
	}
}

// A host that refuses a connection is on; one that lets it time out is not.
func TestUpCountsARefusalAsAnAnswer(t *testing.T) {
	for refusal, want := range map[error]bool{syscall.ECONNREFUSED: true, context.DeadlineExceeded: false} {
		prober := testProber(nil, func(context.Context, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Err: refusal}
		})
		if up, err := prober.Up(context.Background(), "192.168.1.20", []int{8081}); err != nil || up != want {
			t.Errorf("%v: up=%v err=%v, want %v", refusal, up, err, want)
		}
	}
}

func TestProbeRefusesBlockedTargets(t *testing.T) {
	dns := map[string][]string{"bad.example.test": {"192.168.1.20", "169.254.169.254"}, "self.example.test": {"192.168.1.10"}, "none.example.test": nil}
	for _, host := range []string{"127.0.0.1", "::1", "169.254.169.254", "fd00:ec2::254", "100.100.100.200", "169.254.3.4", "fe80::1", "192.168.1.10", "192.168.1.255",
		"224.0.0.251", "0.0.0.0", "255.255.255.255", "::ffff:127.0.0.1", "bad.example.test", "self.example.test", "none.example.test", "nas.local", "nas", "192.168.1.0/24", ""} {
		dialed := false
		prober := testProber(dns, func(context.Context, string) (net.Conn, error) { dialed = true; return openConn(), nil })
		if _, _, err := prober.Probe(context.Background(), host); !errors.Is(err, ErrRefusedTarget) || dialed {
			t.Errorf("%q: err=%v dialed=%v, want a refusal before any dial", host, err, dialed)
		}
	}
}

func TestProbeBounds(t *testing.T) {
	var mu sync.Mutex
	running, peak := 0, 0
	prober := testProber(nil, func(ctx context.Context, _ string) (net.Conn, error) {
		mu.Lock()
		running++
		peak = max(peak, running)
		mu.Unlock()
		defer func() { mu.Lock(); running--; mu.Unlock() }()
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > probePortTimeout {
			t.Error("port dial without its 1.5 s bound")
		}
		<-ctx.Done() // a host that never answers
		return nil, ctx.Err()
	})
	started := time.Now()
	open, _, err := prober.Probe(context.Background(), "192.168.1.20")
	if err != nil || len(open) != 0 || peak > probeConcurrency || peak == 0 {
		t.Fatalf("open=%v err=%v peak=%d", open, err, peak)
	}
	// 21 ports, 16 at a time, 1.5 s each: two rounds, well inside the 10 s bound.
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("probe took %v", elapsed)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if open, _, _ := prober.Probe(cancelled, "192.168.1.20"); len(open) != 0 {
		t.Fatal("cancelled probe found ports")
	}
}

// A host's DNS and time servers are found by their own answers; a UDP port that answers anything else is not reported.
func TestProbeAsksUDPServices(t *testing.T) {
	answer := map[string]func(question []byte) []byte{
		"192.168.1.20:53": func(q []byte) []byte {
			if string(q[4:]) != "\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x01" {
				t.Errorf("not a DNS question for the root's name servers: %x", q)
			}
			return append([]byte{q[0], q[1], 0x81, 0x80}, q[4:]...)
		},
		"192.168.1.20:123": func(q []byte) []byte { return append([]byte{0x24}, make([]byte, 47)...) }, // an answer to another question
	}
	prober := testProber(nil, func(context.Context, string) (net.Conn, error) { return nil, errors.New("refused") })
	prober.Dial = func(_ context.Context, network, address string) (net.Conn, error) {
		if network == "tcp" {
			return nil, errors.New("refused")
		}
		near, far := net.Pipe()
		go func() {
			buffer := make([]byte, 512)
			if n, err := far.Read(buffer); err == nil {
				_, _ = far.Write(answer[address](buffer[:n]))
			}
		}()
		return near, nil
	}
	open, udp, err := prober.Probe(context.Background(), "192.168.1.20")
	if err != nil || len(open) != 0 || !slices.Equal(udp, []int{53}) {
		t.Fatalf("tcp=%v udp=%v err=%v", open, udp, err)
	}
}
