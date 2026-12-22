package udpflow

import (
	"math/rand/v2"
	"net/netip"
	"testing"
	"time"
)

func addr(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }

var start = time.Unix(1_800_000_000, 0)

// Each real protocol's first contact passes the reply limit, with its real packet sizes (UDP payload bytes). echo is a
// packet of the client that carries what the service told it, as that protocol does.
func TestFirstContactOfRealProtocols(t *testing.T) {
	type step struct {
		in, out int
		echo    bool
	}
	for name, steps := range map[string][]step{
		"RakNet unconnected ping, long MOTD":    {{in: 33, out: 35 + 340}},
		"RakNet open connection 1 and 2":        {{in: 1464, out: 28}, {in: 60, out: 35}},
		"A2S_INFO without challenge":            {{in: 25, out: 1400}},
		"A2S_INFO with challenge":               {{in: 25, out: 9}, {in: 29, out: 1400, echo: true}},
		"A2S_PLAYER with challenge":             {{in: 9, out: 9}, {in: 9, out: 1400, echo: true}},
		"A2S_PLAYER without challenge":          {{in: 9, out: 1400}},
		"A2S_RULES, two packets, no challenge":  {{in: 9, out: 1400}, {out: 1260}},
		"A2S_RULES with challenge, six packets": {{in: 9, out: 9}, {in: 9, out: 1400, echo: true}, {out: 1400}, {out: 1400}, {out: 1400}, {out: 1400}, {out: 1400}},
		"WireGuard handshake":                   {{in: 148, out: 92}, {in: 32, out: 32, echo: true}},
		"QUIC Initial, large certificate":       {{in: 1200, out: 1200}, {out: 1200}, {out: 1200}, {in: 1200, out: 1200, echo: true}, {out: 1200}, {out: 1200}},
		"DNS, EDNS 1232":                        {{in: 40, out: 1232}},
		"DNS, EDNS 4096":                        {{in: 40, out: 4096}},
		"STUN binding":                          {{in: 20, out: 108}},
		"DTLS ClientHello, HelloVerify, flight": {{in: 180, out: 60}, {in: 212, out: 1400, echo: true}, {out: 1400}, {out: 1400}},
	} {
		t.Run(name, func(t *testing.T) {
			table := NewTable(NewShared(DefaultLimits()), 0)
			client, now := addr("192.0.2.1:4000"), start
			var told []byte
			for i, s := range steps {
				now = now.Add(30 * time.Millisecond)
				if s.in > 0 {
					packet := secret(s.in)
					if s.echo {
						copy(packet[s.in-4:], told[len(told)-4:])
					}
					if v := table.Inbound(client, packet, now); v != Pass {
						t.Fatalf("step %d in: %s", i, v)
					}
				}
				told = secret(s.out)
				if v := table.Outbound(client, told, now); v != Pass {
					t.Fatalf("step %d out: %s", i, v)
				}
			}
		})
	}
}

func TestNothingGoesToAnAddressWithoutALiveFlow(t *testing.T) {
	limits := DefaultLimits()
	table := NewTable(NewShared(limits), 0)
	client := addr("[2001:db8::1]:5000")
	if v := table.Outbound(client, make([]byte, 1), start); v != DropNoFlow {
		t.Fatalf("never sent: %s", v)
	}
	table.Inbound(client, make([]byte, 10), start)
	if v := table.Outbound(client, make([]byte, 10), start.Add(limits.IdleFirstPacket+time.Second)); v != DropNoFlow {
		t.Fatalf("after the first idle time: %s", v)
	}
	prove(t, table, client, start)
	if v := table.Outbound(client, make([]byte, 100_000), start.Add(limits.Idle)); v != Pass {
		t.Fatalf("a proven flow within its idle time: %s", v)
	}
	if left := table.Expire(start.Add(2*limits.Idle + time.Second)); left != 0 {
		t.Fatalf("%d flows left after the idle time", left)
	}
}

func TestLimitsPerClientAndPerTable(t *testing.T) {
	limits := DefaultLimits()
	limits.Flows, limits.FlowsPerClient, limits.NewPerClient = 4, 2, Rate{100, 100}
	shared := NewShared(limits)
	table := NewTable(shared, 0)
	for i, want := range []Verdict{Pass, Pass, DropClientLimit} {
		if v := table.Inbound(netip.AddrPortFrom(netip.MustParseAddr("192.0.2.1"), uint16(1000+i)), make([]byte, 1), start); v != want {
			t.Fatalf("flow %d of one client: %s, want %s", i, v, want)
		}
	}
	// One IPv6 host owns a /64: its addresses are one client.
	for i, want := range []Verdict{Pass, Pass, DropClientLimit} {
		address := netip.MustParseAddr([]string{"2001:db8::1", "2001:db8::2", "2001:db8::3"}[i])
		if v := table.Inbound(netip.AddrPortFrom(address, 9), make([]byte, 1), start); v != want {
			t.Fatalf("flow %d of one /64: %s, want %s", i, v, want)
		}
	}
	// The table is full: an unproven flow makes room, proven ones stay.
	prove(t, table, addr("192.0.2.1:1000"), start)
	for i := range 10 {
		if v := table.Inbound(netip.AddrPortFrom(netip.AddrFrom4([4]byte{203, 0, 113, byte(i)}), 7), make([]byte, 1), start); v != Pass {
			t.Fatalf("new client %d while spoofed flows fill the table: %s", i, v)
		}
	}
	if v := table.Outbound(addr("192.0.2.1:1000"), make([]byte, 5000), start); v != Pass {
		t.Fatalf("the proven flow was pushed out: %s", v)
	}
	table.Close(start)
	if shared.flows != 0 {
		t.Fatalf("%d flows still counted after close", shared.flows)
	}
}

func TestPacketRateIsPerClient(t *testing.T) {
	limits := DefaultLimits()
	limits.Packets = Rate{10, 10}
	table := NewTable(NewShared(limits), 0)
	flood, quiet := addr("192.0.2.1:1"), addr("192.0.2.2:1")
	dropped := 0
	for range 100 {
		if table.Inbound(flood, make([]byte, 1), start) == DropPacketRate {
			dropped++
		}
	}
	if dropped != 90 || table.Inbound(quiet, make([]byte, 1), start) != Pass {
		t.Fatalf("dropped %d of the flood's 100 packets, or the quiet client's", dropped)
	}
}

func TestOneClientCannotUseTheRateOfOthers(t *testing.T) {
	limits := DefaultLimits()
	limits.NewFlows, limits.NewPerClient = Rate{1, 10}, Rate{1, 3}
	table := NewTable(NewShared(limits), 0)
	for port := range 1000 {
		table.Inbound(netip.AddrPortFrom(netip.MustParseAddr("192.0.2.1"), uint16(port+1)), make([]byte, 1), start)
	}
	if v := table.Inbound(addr("192.0.2.2:1"), make([]byte, 1), start); v != Pass {
		t.Fatalf("a second client during one address's flood of new flows: %s", v)
	}
}

var random = rand.New(rand.NewChaCha8([32]byte{1}))

// secret is n bytes a service made up for one client.
func secret(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		for out[i] = byte(random.Uint32()); i > 0 && out[i] == out[i-1]; out[i] = byte(random.Uint32()) {
		}
	}
	return out
}

func prove(t *testing.T, table *Table, client netip.AddrPort, now time.Time) {
	t.Helper()
	token := secret(8)
	table.Inbound(client, []byte("hello"), now)
	if v := table.Outbound(client, token, now); v != Pass {
		t.Fatal(v)
	}
	table.Inbound(client, token, now)
	if f := table.flows[client]; f == nil || f.trust != proven {
		t.Fatal("a client that sent the service's secret back is not proven")
	}
}

// A real client gets everything once it sends back what the service told it alone, as its protocol makes it do.
func TestRealClientGetsItsFullData(t *testing.T) {
	type exchange struct{ first, reply, second func(token []byte) []byte }
	head := func(prefix string, size int) func([]byte) []byte {
		return func(token []byte) []byte {
			out := make([]byte, size)
			copy(out[copy(out, prefix):], token)
			return out
		}
	}
	hello := func(size int) func([]byte) []byte { return func([]byte) []byte { return make([]byte, size) } }
	for name, c := range map[string]struct {
		token int
		exchange
	}{
		"WireGuard receiver index":      {4, exchange{hello(148), head("\x02\x00\x00\x00", 92), head("\x04\x00\x00\x00", 128)}},
		"QUIC 8-byte connection ID":     {8, exchange{hello(1200), head("\xc0\x00\x00\x00\x01\x05abcde\x08", 1200), head("\x40", 40)}},
		"QUIC 4-byte connection ID":     {4, exchange{hello(1200), head("\xc0\x00\x00\x00\x01\x05abcde\x04", 1200), head("\x40", 40)}},
		"Steam challenge":               {4, exchange{hello(25), head("\xff\xff\xff\xffA", 9), func(token []byte) []byte { return append(make([]byte, 25), token...) }}},
		"DTLS cookie":                   {20, exchange{hello(180), head("\x16\xfe\xff\x00\x00\x00\x00\x00\x00\x00\x00\x00\x23\x03\x00\x00\x17\x00\x00\x00\x00\x00\x00\x00\x17\xfe\xff\x14", 60), func(token []byte) []byte { return append(make([]byte, 60-20), token...) }}},
		"ICE check of the service":      {12, exchange{hello(100), head("\x00\x01\x00\x50\x21\x12\xa4\x42", 100), head("\x01\x01\x00\x2c\x21\x12\xa4\x42", 64)}},
		"RakNet time, last in a packet": {4, exchange{hello(60), func(token []byte) []byte { return append(make([]byte, 180), token...) }, func(token []byte) []byte { return append(make([]byte, 170), token...) }}},
	} {
		t.Run(name, func(t *testing.T) {
			table, client, token := NewTable(NewShared(DefaultLimits()), 0), addr("192.0.2.1:4000"), secret(c.token)
			table.Inbound(client, c.first(token), start)
			if v := table.Outbound(client, c.reply(token), start); v != Pass {
				t.Fatal(v)
			}
			table.Inbound(client, c.second(token), start)
			for i := range 10_000 {
				if v := table.Outbound(client, make([]byte, 1400), start); v != Pass {
					t.Fatalf("after %d KB: %s", i*1400>>10, v)
				}
			}
		})
	}
}

// A service that answers a 15-byte question with a megabyte, as an open Memcached does, and an attacker who forges the
// victim's address: what reaches the victims stays within the allowance, however the attacker spreads or repeats it.
func TestForgedSendersOfAnAmplifier(t *testing.T) {
	limits := DefaultLimits()
	const seconds, perSecond = 30, 400
	question := []byte("\x00\x01\x00\x00\x00\x01\x00\x00get k\r\n")
	piece := append([]byte("\x00\x01\x00\x00\x02\xe9\x00\x00VALUE k 0 1048576\r\n"), secret(1370)...) // the same for everyone
	type attack struct {
		tables int
		sender func(i int) netip.AddrPort
		packet func(i int) []byte
		most   float64 // bytes beyond 3x
	}
	victim := netip.MustParseAddr("198.51.100.7")
	same := func(int) []byte { return question }
	perAddress := func(r Rate) float64 { return r.Burst + seconds*r.PerSecond }
	one := perAddress(limits.Reply)
	repeated := one + perAddress(limits.ReplyAgain)
	for name, a := range map[string]attack{
		"many flows to one victim":                       {1, func(i int) netip.AddrPort { return netip.AddrPortFrom(victim, uint16(1024+i)) }, same, one},
		"many flows to one victim through many tunnels":  {50, func(i int) netip.AddrPort { return netip.AddrPortFrom(victim, uint16(1024+i)) }, same, one},
		"one flow that repeats":                          {1, func(int) netip.AddrPort { return netip.AddrPortFrom(victim, 4000) }, same, repeated},
		"repeating flows to one victim, many tunnels":    {50, func(i int) netip.AddrPort { return netip.AddrPortFrom(victim, uint16(4000+i%100)) }, same, repeated},
		"repeats what the attacker saw the service send": {1, func(int) netip.AddrPort { return netip.AddrPortFrom(victim, 4000) }, func(i int) []byte { return piece[:40] }, repeated},
		"another victim each time, many tunnels": {50, func(i int) netip.AddrPort {
			return netip.AddrPortFrom(netip.AddrFrom4([4]byte{100, 64, byte(i >> 8), byte(i)}), 4000)
		}, same, perAddress(limits.ReplyAll)},
	} {
		t.Run(name, func(t *testing.T) {
			shared := NewShared(limits)
			var tables []*Table
			for range a.tables {
				tables = append(tables, NewTable(shared, 0))
				// the attacker asked once from its own address and knows the answer
				own := addr("203.0.113.9:9")
				tables[len(tables)-1].Inbound(own, question, start)
				tables[len(tables)-1].Outbound(own, piece, start)
			}
			var in, out int
			now := start
			for i := range seconds * perSecond {
				now = now.Add(time.Second / perSecond)
				table, from, packet := tables[i%len(tables)], a.sender(i), a.packet(i)
				in += WireSize(len(packet))
				if table.Inbound(from, packet, now) != Pass {
					continue
				}
				for range 1 << 20 / len(piece) {
					if table.Outbound(from, piece, now) != Pass {
						break
					}
					out += WireSize(len(piece))
				}
			}
			if beyond := float64(out - amplification*in); beyond > a.most {
				t.Fatalf("%d bytes for %d: %.0f beyond 3x, more than %.0f", out, in, beyond, a.most)
			}
			if out == 0 {
				t.Fatal("no reply passed at all")
			}
			t.Logf("%d bytes for %d: factor %.0f, %.1f kB/s, headers included; the service offered factor %d of the payload",
				out, in, float64(out)/float64(in), float64(out)/seconds/1000, 1<<20/len(question))
		})
	}
}

// Headers count too: a service that answers with an endless stream of empty or tiny packets sends a forged address no
// more than any other service does.
func TestTinyRepliesAreLimited(t *testing.T) {
	limits, victim := DefaultLimits(), addr("198.51.100.7:4000")
	for _, reply := range [][]byte{nil, {1}} {
		for name, repeats := range map[string]bool{"one packet": false, "one that repeats": true} {
			table, now, in, out := NewTable(NewShared(limits), 0), start, 0, 0
			for i := range 30_000 { // 30 s, 1000 questions and 20,000 answers a second
				now = now.Add(time.Millisecond)
				if i == 0 || repeats {
					table.Inbound(victim, nil, now)
					in += WireSize(0)
				}
				for range 20 {
					if table.Outbound(victim, reply, now) == Pass {
						out += WireSize(len(reply))
					}
				}
			}
			most := limits.ReplyPacket
			if repeats {
				most = int(limits.Reply.Burst + limits.ReplyAgain.Burst + 30*(limits.Reply.PerSecond+limits.ReplyAgain.PerSecond))
			}
			if beyond := out - amplification*in; beyond > most || out == 0 {
				t.Errorf("%s, %d-byte replies: %d bytes for %d, %d beyond 3x, want at most %d", name, len(reply), out, in, beyond, most)
			}
		}
	}
}

// Random bytes do not guess a token, and a client's own bytes sent back to it are none.
func TestWhatIsNoProof(t *testing.T) {
	table, client := NewTable(NewShared(DefaultLimits()), 0), addr("192.0.2.1:4000")
	own := secret(300)
	table.Inbound(client, own, start)
	table.Outbound(client, own[100:180], start)
	table.Inbound(client, own[100:140], start)
	now := start
	for range 5000 {
		now = now.Add(time.Millisecond)
		table.Outbound(client, secret(64), now)
		table.Inbound(client, secret(32), now)
	}
	if table.flows[client].trust != again {
		t.Fatal("a client that never received a reply is proven")
	}
}

func TestProvenClientsOutliveTheirTable(t *testing.T) {
	shared, client := NewShared(DefaultLimits()), addr("192.0.2.1:4000")
	old, replacement := NewTable(shared, 0), NewTable(shared, 0)
	prove(t, old, client, start)
	replacement.Trust(old.Proven(), start)
	replacement.Inbound(client, []byte("x"), start)
	if v := replacement.Outbound(client, make([]byte, MaxPacket), start); v != Pass {
		t.Fatalf("a client proven before the restart: %s", v)
	}
	stranger := addr("192.0.2.2:4000")
	replacement.Inbound(stranger, []byte("x"), start)
	if v := replacement.Outbound(stranger, make([]byte, MaxPacket), start); v != DropReplyLimit {
		t.Fatalf("another client: %s", v)
	}
}
