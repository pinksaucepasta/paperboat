package privatetunnelproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
)

// LANSource is the local daemon's route table as the proxy sees it (lanroute.Router in the daemon; a local API
// client in hostd's worker). Routes feeds the PAC; OpenLAN decides and opens one stream for host:port, so the
// proxy holds no LAN rule of its own. Requests for tunnel hosts never reach it.
type LANSource interface {
	LANRoutes(context.Context) (lanroute.Routes, error)
	OpenLAN(context.Context, string, uint16) (net.Conn, error)
}

// lanRoutes returns the daemon's table, or its last answer while it cannot answer (restarting): browsers then keep
// asking the proxy, which refuses, instead of silently leaving the exit node. One failure streak is reported once.
func (p *AccessProxy) lanRoutes(ctx context.Context) lanroute.Routes {
	if p.lan == nil {
		return lanroute.Routes{}
	}
	routes, err := p.lan.LANRoutes(ctx)
	p.mu.Lock()
	report := err != nil && !p.lanFailing
	p.lanFailing = err != nil
	save := err == nil && routes.Exit != p.exitKept // also after a failed write
	if err == nil {
		p.lanKnown = lanroute.Routes{Exit: routes.Exit, ExitNode: routes.ExitNode, ExitDirect: routes.ExitDirect} // Moved is for pb; it must not change the PAC
	}
	routes = p.lanKnown
	p.mu.Unlock()
	if save {
		if err := saveExitRule(p.exitFile, routes.Exit); err != nil {
			observePrivateAccessAttempt(ctx, err)
		} else {
			p.mu.Lock()
			p.exitKept = routes.Exit
			p.mu.Unlock()
		}
	}
	if report && ctx.Err() == nil {
		observePrivateAccessAttempt(ctx, fmt.Errorf("reading LAN routes from the local daemon: %w", err))
	}
	return routes
}

// errLANNotAnswering: the publishing machine reached nothing at the address (a 502, not our failure).
var errLANNotAnswering = errors.New("nothing is answering at the LAN address")

// lanAnswer is a LAN refusal or dial failure carrying the sentence the browser shows ("No access to port 5432 of
// nas.home…", "Nothing is answering on port 8080 of 192.168.1.5.").
type lanAnswer struct {
	base    error // ErrAccessForbidden or errLANNotAnswering
	message string
	refused bool // the far host refused the connection: nothing listens on the port
}

func (e *lanAnswer) Error() string { return e.message }
func (e *lanAnswer) Unwrap() error { return e.base }

// lanError maps the route table's refusals to the proxy's own access errors.
func lanError(err error) error {
	var refusal *lanroute.Refusal
	if errors.As(err, &refusal) && refusal.Message != "" && !strings.ContainsAny(refusal.Message, "\r\n") {
		base := ErrAccessForbidden
		if errors.Is(refusal.Err, lanroute.ErrNotAnswering) || refusal.Err == lanroute.ErrOffline {
			base = errLANNotAnswering
		}
		return &lanAnswer{base: base, message: refusal.Message, refused: refusal.Err == lanroute.ErrPortClosed}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errors.Join(ErrAccessTemporarilyUnavailable, err)
}

// normalizeLANAuthority parses host:port for a LAN or exit request: a DNS name (normalized like tunnel hosts) or
// an IP literal (canonical, brackets dropped), and a port 1-65535.
func normalizeLANAuthority(authority string) (string, uint16, error) {
	if strings.TrimSpace(authority) != authority || strings.ContainsAny(authority, "\r\n\x00/@") {
		return "", 0, ErrAccessProxyInvalid
	}
	host, portText, err := net.SplitHostPort(authority)
	if err != nil {
		return "", 0, ErrAccessProxyInvalid
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 || strconv.FormatUint(port, 10) != portText {
		return "", 0, ErrAccessProxyInvalid
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return "", 0, ErrAccessProxyInvalid
		}
		return addr.Unmap().String(), uint16(port), nil
	}
	host, err = normalizeAccessHost(host)
	if err != nil {
		return "", 0, err
	}
	return host, uint16(port), nil
}

// openLAN opens one LAN or exit stream within the proxy's open bound.
func (p *AccessProxy) openLAN(ctx context.Context, host string, port uint16) (io.ReadWriteCloser, error) {
	if p.lan == nil {
		return nil, ErrAccessForbidden
	}
	conn, err := p.lan.OpenLAN(ctx, host, port)
	if err != nil {
		return nil, lanError(err)
	}
	return conn, nil
}

// openForBrowser is openLAN for a browser's request (CONNECT or plain HTTP). One that is open when the user turns the exit
// node off sends everything here until it has read the new PAC: it is connected directly, as it will connect itself then.
// Only the daemon's answer that the user has none selected does that; an exit node that is offline, withdrawn or not
// known is refused, and so is a program set to the SOCKS5 address, which must never go direct.
func (p *AccessProxy) openForBrowser(ctx context.Context, host string, port uint16) (io.ReadWriteCloser, error) {
	if p.lan == nil {
		return nil, ErrAccessForbidden
	}
	conn, err := p.lan.OpenLAN(ctx, host, port)
	if err == nil {
		return conn, nil
	}
	if !errors.Is(err, lanroute.ErrExitOff) {
		return nil, lanError(err)
	}
	direct, err := p.dialDirect(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
	if err != nil {
		return nil, errors.Join(errLANNotAnswering, context.Cause(ctx))
	}
	return directStream{direct.(*net.TCPConn)}, nil
}

// directStream ends like the stream of a former exit node once one is selected (endOtherExits).
type directStream struct{ *net.TCPConn }

const directNode = "direct"

func (directStream) ExitNode() string { return directNode }

// serveForward relays one absolute-URI plain-HTTP request (GET http://host:port/path, and the other methods a
// browser sends through a proxy) to a LAN or exit route over a fresh stream. Tunnel hosts are HTTPS-only and
// never take this path. The origin's own cookies and credentials pass through, as through any forward proxy;
// the proxy's are dropped.
func (p *AccessProxy) serveForward(writer http.ResponseWriter, request *http.Request, owner *accessRequestFailureOwner) {
	if scheme := request.URL.Scheme; scheme != "http" && scheme != "ws" || request.URL.User != nil || p.lan == nil {
		_ = writeAccessProxyError(writer, http.StatusBadRequest)
		return
	}
	authority := request.URL.Host
	if request.URL.Port() == "" {
		authority = net.JoinHostPort(strings.Trim(request.URL.Host, "[]"), "80")
	}
	host, port, err := normalizeLANAuthority(authority)
	if err != nil {
		_ = writeAccessProxyError(writer, http.StatusBadRequest)
		return
	}
	if leased, err := p.leaseHost(request.Context(), host); err != nil || leased {
		status := http.StatusBadRequest // tunnel hosts are HTTPS only
		if err != nil {
			status = http.StatusServiceUnavailable // unknown whether it is a tunnel host: fail closed
		}
		_ = writeAccessProxyError(writer, status)
		return
	}
	forward := &httputil.ReverseProxy{
		Rewrite: func(out *httputil.ProxyRequest) {
			out.Out.Header.Del("Proxy-Authorization")
			out.Out.Header.Del("Proxy-Connection")
			out.Out.Host = request.Host
			out.Out.URL.Scheme = "http" // Safari asks for a WebSocket with ws://
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				opening, cancel := context.WithTimeout(ctx, p.openWait)
				defer cancel()
				stream, err := p.openForBrowser(opening, host, port)
				if err != nil {
					return nil, err
				}
				conn, ok := stream.(net.Conn)
				if !ok {
					_ = stream.Close()
					return nil, ErrAccessTemporarilyUnavailable
				}
				p.track(conn, true)
				p.trackExit(conn, conn)
				return trackedConn{Conn: conn, proxy: p}, nil
			},
			DisableKeepAlives:      true, // one stream per request: each one carries its own fresh grant
			ResponseHeaderTimeout:  time.Minute,
			MaxResponseHeaderBytes: maximumAccessHeaderBytes,
		},
		ErrorHandler: func(writer http.ResponseWriter, _ *http.Request, err error) {
			// The transport may wrap the stream's refusal; keep it a quiet 403 like a refused CONNECT.
			status := http.StatusBadGateway
			var answer *lanAnswer
			switch {
			case errors.As(err, &answer):
				status, err = accessHTTPStatus(answer), answer
			case errors.Is(err, ErrAccessForbidden):
				status, err = http.StatusForbidden, ErrAccessForbidden
			case errors.Is(err, ErrAccessAuthentication):
				status, err = http.StatusUnauthorized, ErrAccessAuthentication
			case errors.Is(err, ErrAccessTemporarilyUnavailable):
				status = http.StatusServiceUnavailable
			}
			owner.writeFailure(writer, status, err)
		},
	}
	forward.ServeHTTP(writer, request)
}

// leaseHost reports whether host is one of the current tunnel routes, which keep their HTTPS-only rule. While the server
// does not give the list, the last one decides: what it does not name goes on through an exit node in use.
func (p *AccessProxy) leaseHost(ctx context.Context, host string) (bool, error) {
	p.pacMu.RLock()
	last := p.pacRoutes
	p.pacMu.RUnlock()
	listing, cancel := ctx, context.CancelFunc(func() {})
	if last != nil {
		listing, cancel = context.WithTimeout(ctx, leaseListWait)
	}
	routes, err := p.snapshot(listing)
	cancel()
	if last != nil && ctx.Err() == nil && (errors.Is(err, ErrAccessTemporarilyUnavailable) || errors.Is(err, context.DeadlineExceeded)) {
		routes, err = last, nil
	}
	if err != nil {
		return false, err
	}
	normalized, err := normalizeAccessRoutes(routes)
	return err == nil && accessHostAllowed(host, normalized), err
}

// leaseListWait bounds the wait for the tunnel list when there is an earlier one.
const leaseListWait = 2 * time.Second

// trackedConn leaves the proxy's active set when the request's stream closes.
type trackedConn struct {
	net.Conn
	proxy *AccessProxy
}

func (c trackedConn) Close() error {
	c.proxy.track(c.Conn, false)
	return c.Conn.Close()
}
