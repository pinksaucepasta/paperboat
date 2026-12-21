package privatepreviewproxy

import (
	"context"
	"encoding/json"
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
// proxy holds no LAN rule of its own. Requests for preview hosts never reach it.
type LANSource interface {
	LANRoutes(context.Context) (lanroute.Routes, error)
	OpenLAN(context.Context, string, uint16) (net.Conn, error)
}

// lanRoutes returns the daemon's table, or an empty one while it cannot answer (signed out, restarting): previews
// keep working and LAN routes come back at the next poll. One failure streak is reported once.
func (p *AccessProxy) lanRoutes(ctx context.Context) lanroute.Routes {
	if p.lan == nil {
		return lanroute.Routes{}
	}
	routes, err := p.lan.LANRoutes(ctx)
	p.mu.Lock()
	report := err != nil && !p.lanFailing
	p.lanFailing = err != nil
	p.mu.Unlock()
	if report && ctx.Err() == nil {
		observePrivateAccessAttempt(ctx, fmt.Errorf("reading LAN routes from the local daemon: %w", err))
	}
	if err != nil {
		return lanroute.Routes{}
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
}

func (e *lanAnswer) Error() string { return e.message }
func (e *lanAnswer) Unwrap() error { return e.base }

// lanError maps the route table's refusals to the proxy's own access errors.
func lanError(err error) error {
	var refusal *lanroute.Refusal
	if errors.As(err, &refusal) && refusal.Message != "" && !strings.ContainsAny(refusal.Message, "\r\n") {
		base := ErrAccessForbidden
		if errors.Is(refusal, lanroute.ErrNotAnswering) {
			base = errLANNotAnswering
		}
		return &lanAnswer{base: base, message: refusal.Message}
	}
	if errors.Is(err, lanroute.ErrNotRouted) {
		return ErrAccessForbidden
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errors.Join(ErrAccessTemporarilyUnavailable, err)
}

// normalizeLANAuthority parses host:port for a LAN or exit request: a DNS name (normalized like preview hosts) or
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

// renderLANPAC writes the PAC statements for LAN routes: exact service names, IPv4 ranges with isInNet and IPv6
// ranges with isInNetEx (where the browser has it), each only for IP-literal hosts so no rule makes the browser
// resolve a name, then the exit rule's statements. They follow the preview rules, before the final DIRECT. An
// entry that is not a valid name or canonical range is left out (that name goes DIRECT), never the whole PAC.
func renderLANPAC(builder *strings.Builder, routes lanroute.Routes) {
	for _, host := range routes.Hosts {
		normalized, err := normalizeAccessHost(host)
		if err != nil {
			continue
		}
		encoded, _ := json.Marshal(normalized)
		fmt.Fprintf(builder, "  if (host === %s) return proxy;\n", encoded)
	}
	if len(routes.Subnets) > 0 {
		builder.WriteString("  var ip4 = /^\\d+\\.\\d+\\.\\d+\\.\\d+$/.test(host), ip6 = host.indexOf(':') >= 0;\n")
	}
	for _, text := range routes.Subnets {
		prefix, err := netip.ParsePrefix(text)
		if err != nil || prefix != prefix.Masked() || prefix.Addr().Is4In6() {
			continue
		}
		if prefix.Addr().Is4() {
			mask := net.CIDRMask(prefix.Bits(), 32)
			fmt.Fprintf(builder, "  if (ip4 && isInNet(host, %q, %q)) return proxy;\n", prefix.Addr().String(), net.IP(mask).String())
		} else {
			fmt.Fprintf(builder, "  if (ip6 && typeof isInNetEx === 'function' && isInNetEx(host, %q)) return proxy;\n", prefix.String())
		}
	}
	if routes.Exit != "" {
		builder.WriteString(routes.Exit)
		if !strings.HasSuffix(routes.Exit, "\n") {
			builder.WriteString("\n")
		}
	}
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

// serveForward relays one absolute-URI plain-HTTP request (GET http://host:port/path, and the other methods a
// browser sends through a proxy) to a LAN or exit route over a fresh stream. Preview hosts are HTTPS-only and
// never take this path. The origin's own cookies and credentials pass through, as through any forward proxy;
// the proxy's are dropped.
func (p *AccessProxy) serveForward(writer http.ResponseWriter, request *http.Request, owner *accessRequestFailureOwner) {
	if request.URL.Scheme != "http" || request.URL.User != nil || p.lan == nil {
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
	if preview, err := p.previewHost(request.Context(), host); err != nil || preview {
		status := http.StatusBadRequest // preview hosts are HTTPS only
		if err != nil {
			status = http.StatusServiceUnavailable // unknown whether it is a preview host: fail closed
		}
		_ = writeAccessProxyError(writer, status)
		return
	}
	forward := &httputil.ReverseProxy{
		Rewrite: func(out *httputil.ProxyRequest) {
			out.Out.Header.Del("Proxy-Authorization")
			out.Out.Header.Del("Proxy-Connection")
			out.Out.Host = request.Host
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				opening, cancel := context.WithTimeout(ctx, p.openWait)
				defer cancel()
				stream, err := p.openLAN(opening, host, port)
				if err != nil {
					return nil, err
				}
				conn, ok := stream.(net.Conn)
				if !ok {
					_ = stream.Close()
					return nil, ErrAccessTemporarilyUnavailable
				}
				p.track(conn, true)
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

// previewHost reports whether host is one of the current preview routes, which keep their HTTPS-only rule.
func (p *AccessProxy) previewHost(ctx context.Context, host string) (bool, error) {
	routes, err := p.snapshot(ctx)
	if err != nil {
		return false, err
	}
	normalized, err := normalizeAccessRoutes(routes)
	return err == nil && accessHostAllowed(host, normalized), err
}

// trackedConn leaves the proxy's active set when the request's stream closes.
type trackedConn struct {
	net.Conn
	proxy *AccessProxy
}

func (c trackedConn) Close() error {
	c.proxy.track(c.Conn, false)
	return c.Conn.Close()
}
