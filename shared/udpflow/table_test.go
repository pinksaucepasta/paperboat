package udpflow

import (
	"net/netip"
	"testing"
	"time"
)

func addr(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }

var start = time.Unix(1_800_000_000, 0)

// Each real protocol's first contact passes the reply limit, with its real packet sizes (UDP payload bytes).
func TestFirstContactOfRealProtocols(t *testing.T) {
	type step struct{ in, out int }
	for name, steps := range map[string][]step{
		"RakNet unconnected ping, long MOTD":    {{33, 35 + 340}},
		"RakNet open connection 1 and 2":        {{1464, 28}, {60, 35}},
		"A2S_INFO without challenge":            {{25, 1400}},
		"A2S_INFO with challenge":               {{25, 9}, {29, 1400}},
		"A2S_PLAYER with challenge":             {{9, 9}, {9, 1400}},
		"A2S_PLAYER without challenge":          {{9, 1400}},
		"A2S_RULES, two packets, no challenge":  {{9, 1400}, {0, 1260}},
		"A2S_RULES with challenge, six packets": {{9, 9}, {9, 1400}, {0, 1400}, {0, 1400}, {0, 1400}, {0, 1400}, {0, 1400}},
		"WireGuard handshake":                   {{148, 92}, {32, 32}},
		"QUIC Initial, large certificate":       {{1200, 1200}, {0, 1200}, {0, 1200}, {1200, 1200}, {0, 1200}, {0, 1200}},
		"DNS, EDNS 1232":                        {{40, 1232}},
		"DNS, EDNS 4096":                        {{40, 4096}},
		"STUN binding":                          {{20, 108}},
		"DTLS ClientHello, HelloVerify, flight": {{180, 60}, {212, 1400}, {0, 1400}, {0, 1400}},
	} {
		t.Run(name, func(t *testing.T) {
			table := NewTable(NewShared(DefaultLimits()))
			client, now := addr("192.0.2.1:4000"), start
			for i, s := range steps {
				now = now.Add(30 * time.Millisecond)
				if s.in > 0 {
					if v := table.Inbound(client, s.in, now); v != Pass {
						t.Fatalf("step %d in: %s", i, v)
					}
				}
				if v := table.Outbound(client, s.out, now); v != Pass {
					t.Fatalf("step %d out: %s", i, v)
				}
			}
		})
	}
}

// What a spoofed address can be sent, by many flows that never answer: the burst, then the rate, whatever the service says.
func TestSpoofedVictimGetsATrickle(t *testing.T) {
	limits := DefaultLimits()
	table := NewTable(NewShared(limits))
	var in, out int
	now := start
	const seconds = 60
	for i := range seconds * 50 {
		now = now.Add(20 * time.Millisecond)
		victim := netip.AddrPortFrom(netip.MustParseAddr("198.51.100.7"), uint16(1024+i))
		if table.Inbound(victim, 40, now) != Pass {
			continue
		}
		in += 40
		for range 20 {
			if table.Outbound(victim, 1400, now) == Pass {
				out += 1400
			}
		}
	}
	if most := amplification*in + int(limits.Reply.Burst+seconds*limits.Reply.PerSecond); out > most {
		t.Fatalf("the victim got %d bytes for %d, more than %d", out, in, most)
	}
	if out == 0 {
		t.Fatal("no reply passed at all")
	}
}

func TestNothingGoesToAnAddressWithoutALiveFlow(t *testing.T) {
	limits := DefaultLimits()
	table := NewTable(NewShared(limits))
	client := addr("[2001:db8::1]:5000")
	if v := table.Outbound(client, 1, start); v != DropNoFlow {
		t.Fatalf("never sent: %s", v)
	}
	table.Inbound(client, 10, start)
	if v := table.Outbound(client, 10, start.Add(limits.IdleFirstPacket+time.Second)); v != DropNoFlow {
		t.Fatalf("after the first idle time: %s", v)
	}
	table.Inbound(client, 10, start)
	table.Outbound(client, 10, start)
	table.Inbound(client, 10, start.Add(time.Second))
	if v := table.Outbound(client, 100_000, start.Add(limits.Idle)); v != Pass {
		t.Fatalf("an answered flow within its idle time: %s", v)
	}
	if left := table.Expire(start.Add(2*limits.Idle + time.Second)); left != 0 {
		t.Fatalf("%d flows left after the idle time", left)
	}
}

func TestLimitsPerClientAndPerTable(t *testing.T) {
	limits := DefaultLimits()
	limits.Flows, limits.FlowsPerClient, limits.NewPerClient = 4, 2, Rate{100, 100}
	shared := NewShared(limits)
	table := NewTable(shared)
	for i, want := range []Verdict{Pass, Pass, DropClientLimit} {
		if v := table.Inbound(netip.AddrPortFrom(netip.MustParseAddr("192.0.2.1"), uint16(1000+i)), 1, start); v != want {
			t.Fatalf("flow %d of one client: %s, want %s", i, v, want)
		}
	}
	// One IPv6 host owns a /64: its addresses are one client.
	for i, want := range []Verdict{Pass, Pass, DropClientLimit} {
		address := netip.MustParseAddr([]string{"2001:db8::1", "2001:db8::2", "2001:db8::3"}[i])
		if v := table.Inbound(netip.AddrPortFrom(address, 9), 1, start); v != want {
			t.Fatalf("flow %d of one /64: %s, want %s", i, v, want)
		}
	}
	// The table is full: an unanswered flow makes room, answered ones stay.
	table.Outbound(addr("192.0.2.1:1000"), 1, start)
	table.Inbound(addr("192.0.2.1:1000"), 1, start)
	for i := range 10 {
		if v := table.Inbound(netip.AddrPortFrom(netip.AddrFrom4([4]byte{203, 0, 113, byte(i)}), 7), 1, start); v != Pass {
			t.Fatalf("new client %d while spoofed flows fill the table: %s", i, v)
		}
	}
	if v := table.Outbound(addr("192.0.2.1:1000"), 5000, start); v != Pass {
		t.Fatalf("the answered flow was pushed out: %s", v)
	}
	table.Close(start)
	if shared.flows != 0 {
		t.Fatalf("%d flows still counted after close", shared.flows)
	}
}

func TestPacketRateIsPerClient(t *testing.T) {
	limits := DefaultLimits()
	limits.Packets = Rate{10, 10}
	table := NewTable(NewShared(limits))
	flood, quiet := addr("192.0.2.1:1"), addr("192.0.2.2:1")
	dropped := 0
	for range 100 {
		if table.Inbound(flood, 1, start) == DropPacketRate {
			dropped++
		}
	}
	if dropped != 90 || table.Inbound(quiet, 1, start) != Pass {
		t.Fatalf("dropped %d of the flood's 100 packets, or the quiet client's", dropped)
	}
}

func TestOneClientCannotUseTheRateOfOthers(t *testing.T) {
	limits := DefaultLimits()
	limits.NewFlows, limits.NewPerClient = Rate{1, 10}, Rate{1, 3}
	table := NewTable(NewShared(limits))
	for port := range 1000 {
		table.Inbound(netip.AddrPortFrom(netip.MustParseAddr("192.0.2.1"), uint16(port+1)), 1, start)
	}
	if v := table.Inbound(addr("192.0.2.2:1"), 1, start); v != Pass {
		t.Fatalf("a second client during one address's flood of new flows: %s", v)
	}
}
