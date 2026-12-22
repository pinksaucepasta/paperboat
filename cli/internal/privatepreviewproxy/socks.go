package privatepreviewproxy

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// SOCKS5 (RFC 1928) on the proxy's own port, for apps that do not follow the PAC. The first byte of a connection says
// which protocol it speaks, as in tailscale net/proxymux/mux.go; the messages follow net/socks5/socks5.go there. Only
// CONNECT without authentication is served: names travel to the far side and are never resolved on this computer, and
// every request takes the same openRoute as an HTTP CONNECT.
const (
	socksVersion       = 5
	socksNoAuth        = 0
	socksNoMethod      = 0xff
	socksConnect       = 1
	socksAddressIPv4   = 1
	socksAddressDomain = 3
	socksAddressIPv6   = 4

	socksReplyOK                 = 0
	socksReplyFailure            = 1
	socksReplyNotAllowed         = 2
	socksReplyUnreachable        = 4
	socksReplyRefused            = 5
	socksReplyCommandUnsupported = 7
	socksReplyAddressUnsupported = 8
)

// protocolListener hands SOCKS5 connections of the wrapped listener to socks and gives http.Server the rest.
type protocolListener struct {
	net.Listener
	proxy   *AccessProxy
	timeout time.Duration // for the first byte
	http    chan net.Conn
	closed  chan struct{}
	once    sync.Once
}

func newProtocolListener(listener net.Listener, proxy *AccessProxy, timeout time.Duration) *protocolListener {
	l := &protocolListener{Listener: listener, proxy: proxy, timeout: timeout, http: make(chan net.Conn), closed: make(chan struct{})}
	go func() {
		defer safego.Report()
		l.run()
	}()
	return l
}

func (l *protocolListener) run() {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				_ = l.Close()
				return
			}
			select { // out of descriptors, most likely: http.Server retries such errors after a wait too
			case <-l.closed:
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		go func() {
			defer safego.Report()
			l.route(conn)
		}()
	}
}

func (l *protocolListener) route(conn net.Conn) {
	l.proxy.track(conn, true)
	var first [1]byte
	err := conn.SetReadDeadline(time.Now().Add(l.timeout))
	if err == nil {
		_, err = io.ReadFull(conn, first[:])
	}
	if err == nil {
		err = conn.SetReadDeadline(time.Time{})
	}
	if err != nil {
		l.proxy.track(conn, false)
		_ = conn.Close()
		return
	}
	if first[0] == socksVersion {
		l.proxy.serveSOCKS(conn, l.timeout)
		return
	}
	l.proxy.track(conn, false)
	select {
	case l.http <- &peekedConn{Conn: conn, first: first[0]}:
	case <-l.closed:
		_ = conn.Close()
	}
}

func (l *protocolListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.http:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *protocolListener) Close() error {
	var err error
	l.once.Do(func() {
		close(l.closed)
		err = l.Listener.Close()
	})
	return err
}

// peekedConn gives back the byte that was read to tell the protocol.
type peekedConn struct {
	net.Conn
	first byte
	read  bool // only one goroutine reads a connection at a time
}

func (c *peekedConn) Read(b []byte) (int, error) {
	if c.read || len(b) == 0 {
		return c.Conn.Read(b)
	}
	c.read = true
	b[0] = c.first
	return 1, nil
}

// serveSOCKS serves one tracked SOCKS5 connection whose version byte was read.
func (p *AccessProxy) serveSOCKS(conn net.Conn, timeout time.Duration) {
	owner := newAccessRequestFailureOwner(p.runContext)
	relaying := false
	defer func() {
		if !relaying {
			p.track(conn, false)
			_ = conn.Close()
			owner.finish()
		}
	}()
	if !p.gate.allow(conn) { // another OS user, or a peer that cannot be attributed: as for CONNECT, nothing is opened
		return
	}
	if conn.SetDeadline(time.Now().Add(timeout)) != nil {
		return
	}
	host, port, reply := readSOCKSRequest(conn)
	if reply != socksReplyOK {
		if reply != socksNoMethod {
			_ = writeSOCKSReply(conn, reply)
		}
		return
	}
	if conn.SetDeadline(time.Time{}) != nil {
		return
	}
	remote, cancel, err := p.openRoute(owner.ctx, host, port)
	if err != nil {
		owner.fail(err)
		_ = conn.SetWriteDeadline(time.Now().Add(timeout))
		_ = writeSOCKSReply(conn, socksReplyFor(err))
		return
	}
	if err := writeSOCKSReply(conn, socksReplyOK); err != nil {
		cancel(context.Canceled)
		owner.fail(errors.Join(err, remote.Close()))
		return
	}
	relaying = true
	p.relay(owner, cancel, conn, remote)
}

// readSOCKSRequest answers the greeting and reads one CONNECT request. The result is socksReplyOK, the reply that
// refuses the request, or socksNoMethod when there is nothing (more) to answer.
func readSOCKSRequest(conn io.ReadWriter) (host string, port uint16, reply byte) {
	var buffer [255]byte
	read := func(n int) []byte {
		if _, err := io.ReadFull(conn, buffer[:n]); err != nil {
			return nil
		}
		return buffer[:n]
	}
	count := read(1)
	if count == nil {
		return "", 0, socksNoMethod
	}
	methods := read(int(count[0]))
	if methods == nil {
		return "", 0, socksNoMethod
	}
	if !slices.Contains(methods, socksNoAuth) {
		_, _ = conn.Write([]byte{socksVersion, socksNoMethod})
		return "", 0, socksNoMethod
	}
	if _, err := conn.Write([]byte{socksVersion, socksNoAuth}); err != nil {
		return "", 0, socksNoMethod
	}
	header := read(4)
	if header == nil || header[0] != socksVersion {
		return "", 0, socksNoMethod
	}
	command, kind := header[1], header[3]
	switch kind {
	case socksAddressIPv4:
		if raw := read(4); raw != nil {
			host = netip.AddrFrom4([4]byte(raw)).String()
		}
	case socksAddressIPv6:
		if raw := read(16); raw != nil {
			host = netip.AddrFrom16([16]byte(raw)).String()
		}
	case socksAddressDomain:
		if size := read(1); size != nil && size[0] > 0 {
			host = string(read(int(size[0])))
		}
	default:
		return "", 0, socksReplyAddressUnsupported
	}
	raw := read(2)
	switch {
	case host == "" || raw == nil:
		return "", 0, socksNoMethod
	case command != socksConnect:
		return "", 0, socksReplyCommandUnsupported
	}
	host, port, err := normalizeLANAuthority(net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(raw)))))
	if err != nil {
		return "", 0, socksReplyFailure
	}
	return host, port, socksReplyOK
}

func writeSOCKSReply(conn io.Writer, reply byte) error {
	// The bound address is not known here (the far machine dials); RFC 1928 clients ignore it for CONNECT.
	_, err := conn.Write([]byte{socksVersion, reply, 0, socksAddressIPv4, 0, 0, 0, 0, 0, 0})
	return err
}

func socksReplyFor(err error) byte {
	var answer *lanAnswer
	if errors.As(err, &answer) && answer.refused {
		return socksReplyRefused
	}
	switch accessHTTPStatus(err) {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return socksReplyNotAllowed
	case http.StatusBadGateway:
		return socksReplyUnreachable
	}
	return socksReplyFailure
}
