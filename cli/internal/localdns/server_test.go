package localdns

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const domain = "local.example.test"

func testServer() *Server {
	s := &Server{}
	s.Update(Zone{Domains: []string{domain + "."}, Services: map[string][]netip.Addr{
		"NAS.home." + domain: {netip.MustParseAddr("127.100.128.5"), netip.MustParseAddr("127.100.128.9")},
		"v6.home." + domain:  {netip.MustParseAddr("::1")},
	}})
	return s
}

func query(t *testing.T, name string, qtype dnsmessage.Type, opcode dnsmessage.OpCode) []byte {
	t.Helper()
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 4242, RecursionDesired: true, OpCode: opcode})
	if err := builder.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := builder.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: qtype, Class: dnsmessage.ClassINET}); err != nil {
		t.Fatal(err)
	}
	message, err := builder.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return message
}

func parse(t *testing.T, reply []byte) (dnsmessage.Message, []string) {
	t.Helper()
	var message dnsmessage.Message
	if err := message.Unpack(reply); err != nil {
		t.Fatalf("unpack: %v", err)
	}
	var addrs []string
	for _, answer := range message.Answers {
		addrs = append(addrs, netip.AddrFrom4(answer.Body.(*dnsmessage.AResource).A).String())
	}
	return message, addrs
}

// Service names answer their claimed addresses (any case), other names under the domain the browser gateway, the
// probe name this server's own address; non-A questions get no data; names outside the domain are REFUSED.
func TestAnswers(t *testing.T) {
	s := testServer()
	for name, want := range map[string][]string{
		"nas.home." + domain + ".":      {"127.100.128.5", "127.100.128.9"},
		"NaS.HoMe." + domain + ".":      {"127.100.128.5", "127.100.128.9"},
		"home." + domain + ".":          {"127.100.0.1"},
		"8080.home." + domain + ".":     {"127.100.0.1"},
		domain + ".":                    {"127.100.0.1"},
		ProbeLabel + "." + domain + ".": {"127.100.0.53"},
		"v6.home." + domain + ".":       nil, // only IPv4 addresses are served
	} {
		message, got := parse(t, s.Answer(query(t, name, dnsmessage.TypeA, 0)))
		if message.RCode != dnsmessage.RCodeSuccess || !message.Authoritative || message.ID != 4242 || !message.Response || !slices.Equal(got, want) {
			t.Errorf("%s: rcode=%v aa=%v answers=%v, want %v", name, message.RCode, message.Authoritative, got, want)
		}
		if len(message.Questions) != 1 || message.Questions[0].Name.String() != name {
			t.Errorf("%s: question not echoed: %v", name, message.Questions)
		}
	}
	if message, got := parse(t, s.Answer(query(t, "nas.home."+domain+".", dnsmessage.TypeAAAA, 0))); message.RCode != dnsmessage.RCodeSuccess || len(got) != 0 {
		t.Errorf("AAAA: rcode=%v answers=%v", message.RCode, got)
	}
	for _, name := range []string{"example.com.", "example.test.", "notlocal.example.test.", "local.example.test.evil."} {
		if message, got := parse(t, s.Answer(query(t, name, dnsmessage.TypeA, 0))); message.RCode != dnsmessage.RCodeRefused || len(got) != 0 {
			t.Errorf("%s: rcode=%v answers=%v, want REFUSED", name, message.RCode, got)
		}
	}
	if message, _ := parse(t, (&Server{}).Answer(query(t, "home."+domain+".", dnsmessage.TypeA, 0))); message.RCode != dnsmessage.RCodeRefused {
		t.Errorf("a server without a zone answered %v", message.RCode)
	}
}

// Malformed and unexpected messages: garbage and responses get no reply; another opcode NOTIMP; zero or two
// questions FORMERR; another class REFUSED.
func TestMalformedQueries(t *testing.T) {
	s := testServer()
	for name, message := range map[string][]byte{"empty": nil, "short": {1, 2, 3}, "garbage": make([]byte, 64)} {
		if name == "garbage" {
			message[2] = 0x80 // QR: a response
		}
		if reply := s.Answer(message); reply != nil {
			t.Errorf("%s got a reply", name)
		}
	}
	if message, _ := parse(t, s.Answer(query(t, "home."+domain+".", dnsmessage.TypeA, 2))); message.RCode != dnsmessage.RCodeNotImplemented {
		t.Errorf("status opcode: %v", message.RCode)
	}
	for count := range []int{0, 2} {
		builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1})
		_ = builder.StartQuestions()
		for range count * 2 {
			_ = builder.Question(dnsmessage.Question{Name: dnsmessage.MustNewName("home." + domain + "."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
		}
		raw, _ := builder.Finish()
		if message, _ := parse(t, s.Answer(raw)); message.RCode != dnsmessage.RCodeFormatError {
			t.Errorf("%d questions: %v", count*2, message.RCode)
		}
	}
	builder := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 1})
	_ = builder.StartQuestions()
	_ = builder.Question(dnsmessage.Question{Name: dnsmessage.MustNewName("home." + domain + "."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassCHAOS})
	raw, _ := builder.Finish()
	if message, _ := parse(t, s.Answer(raw)); message.RCode != dnsmessage.RCodeRefused {
		t.Errorf("CHAOS class: %v", message.RCode)
	}
	truncated := query(t, "home."+domain+".", dnsmessage.TypeA, 0)
	if message, _ := parse(t, s.Answer(truncated[:len(truncated)-3])); message.RCode != dnsmessage.RCodeFormatError {
		t.Errorf("a truncated question: %v", message.RCode)
	}
}

// The rate bound refuses above the burst until tokens return; an oversized UDP query gets no reply and a TCP one
// closes the connection; a TCP connection answers framed queries.
func TestBounds(t *testing.T) {
	var l limiter
	now := time.Now()
	allowed := 0
	for range burst + 10 {
		if l.allow(now) {
			allowed++
		}
	}
	if allowed != burst || l.allow(now) || !l.allow(now.Add(time.Second)) {
		t.Fatalf("allowed %d of a burst of %d", allowed, burst)
	}

	s := testServer()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, udp, tcp) }()
	defer func() {
		cancel()
		if err := <-done; err != context.Canceled {
			t.Errorf("serve: %v", err)
		}
	}()

	client, err := net.Dial("udp4", udp.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	reply := make([]byte, 2048)
	oversized := append(query(t, "home."+domain+".", dnsmessage.TypeA, 0), make([]byte, maxMessage)...)
	if _, err := client.Write(oversized); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write(query(t, "nas.home."+domain+".", dnsmessage.TypeA, 0)); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := client.Read(reply)
	if err != nil {
		t.Fatal(err)
	}
	if _, got := parse(t, reply[:n]); len(got) != 2 { // the first reply is the valid query's: the oversized got none
		t.Fatalf("udp answers %v", got)
	}

	stream, err := net.Dial("tcp4", tcp.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	message := query(t, "nas.home."+domain+".", dnsmessage.TypeA, 0)
	_, _ = stream.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(message))), message...))
	_ = stream.SetReadDeadline(time.Now().Add(5 * time.Second))
	var size [2]byte
	if _, err := io.ReadFull(stream, size[:]); err != nil {
		t.Fatal(err)
	}
	framed := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(stream, framed); err != nil {
		t.Fatal(err)
	}
	if _, got := parse(t, framed); len(got) != 2 {
		t.Fatalf("tcp answers %v", got)
	}
	_, _ = stream.Write(binary.BigEndian.AppendUint16(nil, maxMessage+1))
	if _, err := stream.Read(size[:]); err == nil {
		t.Fatal("an oversized TCP query kept the connection open")
	}
}
