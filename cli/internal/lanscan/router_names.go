package lanscan

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	routerAsks    = 16 // questions at once
	routerTimeout = time.Second
)

// askRouter asks the router itself (server, port 53) what it calls each target, as most know the names devices gave when
// they got their address: never the DNS server this machine uses, which may be a public one. asked tells which targets
// it got to before ctx ended.
func askRouter(ctx context.Context, server netip.Addr, targets []netip.Addr) (names map[netip.Addr]string, asked map[netip.Addr]bool) {
	names, asked = map[netip.Addr]string{}, map[netip.Addr]bool{}
	var mu sync.Mutex
	next := make(chan netip.Addr)
	var wg sync.WaitGroup
	for range min(routerAsks, len(targets)) {
		wg.Go(func() {
			defer safego.Report()
			for target := range next {
				name := routerName(ctx, netip.AddrPortFrom(server, 53), target)
				mu.Lock()
				asked[target] = true
				if name != "" {
					names[target] = name
				}
				mu.Unlock()
			}
		})
	}
feed:
	for _, target := range targets {
		select {
		case next <- target:
		case <-ctx.Done():
			break feed
		}
	}
	close(next)
	wg.Wait()
	dropShared(names)
	return names, asked
}

// dropShared removes a name given to several addresses: a router's answer for whatever it does not know.
func dropShared(names map[netip.Addr]string) {
	count := map[string]int{}
	for _, name := range names {
		count[name]++
	}
	for ip, name := range names {
		if count[name] > 1 {
			delete(names, ip)
		}
	}
}

func routerName(ctx context.Context, server netip.AddrPort, target netip.Addr) string {
	ctx, cancel := context.WithTimeout(ctx, routerTimeout)
	defer cancel()
	id := randomID()
	query, question, err := reverseQuery(id, target)
	if err != nil {
		return ""
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "udp4", server.String()) // connected: only server's answers arrive
	if err != nil {
		return ""
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	if _, err := conn.Write(query); err != nil {
		return ""
	}
	buffer := make([]byte, 1500)
	for range 4 { // an answer to something else is not the end
		n, err := conn.Read(buffer)
		if err != nil {
			return ""
		}
		if name, ours := reverseAnswer(buffer[:n], id, question); ours {
			return name
		}
	}
	return ""
}

func randomID() uint16 {
	var id [2]byte
	_, _ = rand.Read(id[:])
	return binary.BigEndian.Uint16(id[:])
}

func reverseQuery(id uint16, target netip.Addr) ([]byte, dnsmessage.Question, error) {
	ip := target.As4()
	name, err := dnsmessage.NewName(fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa.", ip[3], ip[2], ip[1], ip[0]))
	question := dnsmessage.Question{Name: name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}
	if err != nil {
		return nil, question, err
	}
	message := dnsmessage.Message{Header: dnsmessage.Header{ID: id, RecursionDesired: true}, Questions: []dnsmessage.Question{question}}
	packet, err := message.Pack()
	return packet, question, err
}

// reverseAnswer reads the first label of the name in an answer; ours is false for a packet that answers something else.
func reverseAnswer(packet []byte, id uint16, asked dnsmessage.Question) (name string, ours bool) {
	undotLabels(packet)
	var parser dnsmessage.Parser
	header, err := parser.Start(packet)
	if err != nil || !header.Response || header.ID != id {
		return "", false
	}
	question, err := parser.Question()
	if err != nil || question.Type != asked.Type || !strings.EqualFold(question.Name.String(), asked.Name.String()) || parser.SkipAllQuestions() != nil {
		return "", false
	}
	for range 8 {
		answer, err := parser.AnswerHeader()
		if err != nil {
			break
		}
		if answer.Type != dnsmessage.TypePTR {
			if parser.SkipAnswer() != nil {
				break
			}
			continue
		}
		body, err := parser.PTRResource()
		if err != nil {
			break
		}
		whole := strings.TrimSuffix(body.PTR.String(), ".")
		if madeUp(whole, addressOf(asked)) {
			break
		}
		first, _, _ := strings.Cut(whole, ".")
		return dotted(first), true
	}
	return "", true
}

// addressOf is the address a reverse question is about.
func addressOf(question dnsmessage.Question) netip.Addr {
	ip, _ := netip.ParseAddr(strings.TrimSuffix(question.Name.String(), ".in-addr.arpa."))
	if !ip.Is4() {
		return ip
	}
	raw := ip.As4()
	return netip.AddrFrom4([4]byte{raw[3], raw[2], raw[1], raw[0]})
}
