// Package dnscap is the resolver every Paperboat dial looks names up with.
package dnscap

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// A DNS server gets raceAfter to answer alone, which keeps the system's order; then the system's other servers are asked
// beside it and the first address wins (tailscaled races its upstreams too: net/dns/resolver/forwarder.go). Another
// server's "there is none" counts only once the first has been silent for dnsServerWait: a company's own server may know
// a name the others do not. A server that did not answer last time is not waited for, except that another's "no such name"
// still gives it raceAfter: it may have lost one packet. When nobody answers a try ends after dnsServerWait, not the
// resolver's 5 s: not every dial has a limit of its own. A server that always needs longer is therefore never heard.
const raceAfter = time.Second

var dnsServerWait = 3 * time.Second // tests shorten it

// New is a resolver of its own (see shared/httptransport on joined lookups) that races the servers. Only Go's own resolver dials
// (Linux); macOS and Windows ask the system.
func New() *net.Resolver { return &net.Resolver{Dial: dialServer} }

// Install has the default resolver race them too: a plain dial of a name (the relay's TCP fallback, magicsock) waited
// the resolver's 5 s per dead server.
func Install() { net.DefaultResolver.Dial = dialServer }

var (
	mutedMu sync.Mutex
	muted   = map[string]bool{} // DNS servers whose last query got no answer
)

// SilentServers lists, by address, the DNS servers that did not answer the last query this process sent them.
func SilentServers() []string {
	mutedMu.Lock()
	defer mutedMu.Unlock()
	var out []string
	for server, silent := range muted {
		if host, _, err := net.SplitHostPort(server); err == nil && silent {
			out = append(out, host)
		}
	}
	slices.Sort(out)
	return out
}

// systemServers are the system's DNS servers, host:port. A variable for tests.
var systemServers = func() []string {
	file, err := os.Open("/etc/resolv.conf")
	if err != nil {
		return nil
	}
	defer file.Close()
	var servers []string
	for lines := bufio.NewScanner(io.LimitReader(file, 64<<10)); lines.Scan(); {
		if fields := strings.Fields(lines.Text()); len(fields) > 1 && fields[0] == "nameserver" && len(servers) < 3 { // the resolver's own limit
			servers = append(servers, net.JoinHostPort(fields[1], "53"))
		}
	}
	return servers
}

type dnsAnswer struct {
	data  []byte
	err   error
	first bool // from the server the resolver chose
}

// racedDNSConn is the resolver's connection to one server; its Read may give another server's answer.
type racedDNSConn struct {
	*net.UDPConn
	server   string
	servers  func() []string // systemServers when it was dialed
	silent   bool            // it did not answer the last query
	ctx      context.Context
	cancel   context.CancelFunc
	answers  chan dnsAnswer
	asked    time.Time
	deadline time.Time
	none     []byte // another server's answer without an address, held for the first server's
}

func (c *racedDNSConn) SetDeadline(t time.Time) error {
	c.deadline = t
	return c.UDPConn.SetDeadline(t)
}

func (c *racedDNSConn) Write(query []byte) (int, error) {
	c.asked = time.Now()
	n, err := c.UDPConn.Write(query)
	if err != nil {
		return n, err
	}
	go c.listen(c.UDPConn, true)
	go c.askOthers(bytes.Clone(query))
	return n, nil
}

func (c *racedDNSConn) askOthers(query []byte) {
	if !c.silent {
		select {
		case <-time.After(raceAfter):
		case <-c.ctx.Done():
			return
		}
	}
	for _, server := range c.servers() {
		if server == c.server {
			continue
		}
		conn, err := (&net.Dialer{}).DialContext(c.ctx, "udp", server)
		if err != nil {
			continue
		}
		context.AfterFunc(c.ctx, func() { _ = conn.Close() })
		if _, err := conn.Write(query); err == nil {
			go c.listen(conn, false)
		}
	}
}

// listen passes on what one server answers until its connection ends.
func (c *racedDNSConn) listen(conn net.Conn, first bool) {
	defer conn.Close()
	buffer := make([]byte, 4<<10)
	for {
		n, err := conn.Read(buffer)
		if err == nil && first {
			setMuted(c.server, false)
		}
		select {
		case c.answers <- dnsAnswer{bytes.Clone(buffer[:n]), err, first}:
		case <-c.ctx.Done():
			return
		}
		if err != nil {
			return
		}
	}
}

func (c *racedDNSConn) Read(b []byte) (int, error) {
	giveUp := c.asked.Add(dnsServerWait)
	if !c.deadline.IsZero() && c.deadline.Before(giveUp) {
		giveUp = c.deadline
	}
	for {
		until := giveUp
		if held := c.asked.Add(raceAfter); c.none != nil && c.silent && held.Before(until) {
			until = held
		}
		timer := time.NewTimer(time.Until(until))
		select {
		case answer := <-c.answers:
			timer.Stop()
			switch {
			case answer.first && answer.err == nil:
				return copy(b, answer.data), nil
			case answer.first && !errors.Is(answer.err, os.ErrDeadlineExceeded):
				return 0, answer.err // refused at once: the resolver asks its next server
			case answer.first || answer.err != nil || len(answer.data) < 12:
			case answer.data[3]&0xf == 0 && (answer.data[6]|answer.data[7] != 0 || c.silent):
				c.noteSilence()
				return copy(b, answer.data), nil
			case (answer.data[3]&0xf == 0 || answer.data[3]&0xf == 3) && c.none == nil:
				c.none = answer.data
			}
		case <-timer.C:
			c.noteSilence()
			if c.none != nil {
				return copy(b, c.none), nil
			}
			return 0, os.ErrDeadlineExceeded
		case <-c.ctx.Done():
			timer.Stop()
			return 0, net.ErrClosed
		}
	}
}

// noteSilence remembers a server that has not answered. A caller that gave the lookup less than a second says nothing
// about the server.
func (c *racedDNSConn) noteSilence() {
	if time.Since(c.asked) >= raceAfter {
		setMuted(c.server, true)
	}
}

// Close ends the race. A server that was silent last time keeps a second to show that it is back.
func (c *racedDNSConn) Close() error {
	c.cancel()
	if c.silent && !c.asked.IsZero() {
		return c.UDPConn.SetDeadline(c.asked.Add(raceAfter))
	}
	return c.UDPConn.Close()
}

func setMuted(server string, silent bool) {
	mutedMu.Lock()
	defer mutedMu.Unlock()
	muted[server] = silent
}

func dialServer(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	udp, ok := conn.(*net.UDPConn)
	if !ok {
		return conn, err
	}
	mutedMu.Lock()
	silent := muted[address]
	mutedMu.Unlock()
	raceCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	return &racedDNSConn{UDPConn: udp, server: address, servers: systemServers, silent: silent, ctx: raceCtx, cancel: cancel, answers: make(chan dnsAnswer)}, err
}
