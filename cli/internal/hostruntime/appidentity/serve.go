package appidentity

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// holdLimit bounds the bytes held while a client may be sending a request line. Common servers refuse longer ones.
	holdLimit = 64 << 10
	// guardLimit is how far guard follows a first line that does not end: Go's server accepts headers up to this size.
	guardLimit = 1 << 20
	// holdPause ends the wait for the rest of a first line when the client pauses, as one that waits for an answer does;
	// requestPause is for a client that has begun an HTTP request.
	holdPause    = time.Second
	requestPause = 30 * time.Second
	// appIdle closes an unused connection before Node's 5 s keep-alive does (tunnelmanager.originIdleConnTimeout).
	appIdle = 4 * time.Second
)

// errUnchecked ends a connection that turned into an HTTP request after its first bytes had passed.
var errUnchecked = errors.New("an HTTP request began too late to be checked")

// Serve joins an admitted private connection to the app until one side ends. A machine's ports are not marked as web or
// not, so the client's first line decides: HTTP goes through a reverse proxy that names who in every request, anything
// else passes byte for byte. dial opens a further connection to the app; app is the first one.
//
// TLS passes unread: an app that does its own TLS gets no headers and must not trust any.
func Serve(ctx context.Context, client, app net.Conn, dial func(context.Context) (net.Conn, error), who Visitor) error {
	held, greeting, request := opening(client, app)
	if request {
		return serveHTTP(ctx, client, held, app, dial, who)
	}
	return Join(
		&conn{Conn: client, reader: &guard{source: io.MultiReader(bytes.NewReader(held), client)}},
		&conn{Conn: app, reader: io.MultiReader(bytes.NewReader(greeting), app)})
}

// opening reads the client's first bytes until they show whether it speaks HTTP. It stops as soon as the app speaks
// first or the client pauses, so no other protocol waits for it. It returns what it read of both sides.
func opening(client, app net.Conn) (held, greeting []byte, request bool) {
	past := time.Unix(1, 0)
	var spoke atomic.Bool
	greeted := make(chan []byte, 1)
	go func() {
		defer safego.Report()
		buffer := make([]byte, 4<<10)
		n, err := app.Read(buffer)
		if n > 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			spoke.Store(true)
			_ = client.SetReadDeadline(past)
		}
		greeted <- buffer[:n]
	}()
	buffer := make([]byte, 4<<10)
	for len(held) < holdLimit {
		var deadline time.Time // nothing is held before the first byte
		if len(held) > 0 {
			deadline = time.Now().Add(holdPause)
			if method, _, ok := bytes.Cut(held, []byte(" ")); ok && slices.Contains(commonMethods, string(method)) {
				deadline = time.Now().Add(requestPause)
			}
		}
		_ = client.SetReadDeadline(deadline)
		if spoke.Load() { // after the deadline is set: the reader above sets its own once spoke is true
			break
		}
		n, err := client.Read(buffer)
		held = append(held, buffer[:n]...)
		kind := firstLine(held)
		request = kind == httpLine
		if kind != unfinished || err != nil {
			break
		}
	}
	_ = app.SetReadDeadline(past)
	greeting = <-greeted
	_ = app.SetReadDeadline(time.Time{})
	_ = client.SetReadDeadline(time.Time{})
	return held, greeting, request && !spoke.Load()
}

var commonMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "PRI"}

type lineKind int

const (
	unfinished lineKind = iota
	otherLine
	httpLine
	// oldLine is "GET <path>" without a version (HTTP/0.9). Redis reads such a line too, and Python's http.server
	// (Flask's development server) reads headers after it.
	oldLine
)

// firstLine says what a client's bytes begin with. It accepts all that lenient servers read as a request line (Python
// splits it at any white space, others skip blank lines before it), because what it calls otherLine is never checked
// again. serveHTTP's own parser then refuses what is not proper HTTP.
func firstLine(data []byte) lineKind {
	data = bytes.TrimLeftFunc(asLatin1(data), blank)
	end := bytes.IndexAny(data, "\r\n")
	line := data
	if end >= 0 {
		line = data[:end]
	}
	words := bytes.FieldsFunc(line, blank)
	if len(words) == 0 {
		return unfinished
	}
	if slices.ContainsFunc(words[0], notToken) {
		return otherLine
	}
	last := words[len(words)-1]
	switch {
	case end < 0:
		return unfinished
	case len(words) > 1 && len(last) >= 5 && strings.EqualFold(string(last[:5]), "http/"):
		return httpLine
	case len(words) == 2 && string(words[0]) == "GET":
		return oldLine
	}
	return otherLine
}

// asLatin1 replaces the bytes above ASCII, which are characters of their own in HTTP: the two that Python counts as
// white space become a space, the others a letter-like byte no method has.
func asLatin1(data []byte) []byte {
	if !slices.ContainsFunc(data, func(b byte) bool { return b >= 0x80 }) {
		return data
	}
	data = slices.Clone(data)
	for i, b := range data {
		if b == 0x85 || b == 0xa0 {
			data[i] = ' '
		} else if b >= 0x80 {
			data[i] = 0x7f
		}
	}
	return data
}

func blank(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' || r >= 0x1c && r <= 0x1f }

// notToken reports a byte no HTTP method has.
func notToken(b byte) bool {
	return b <= ' ' || b >= 0x7f || strings.IndexByte("\"(),/:;<=>?@[\\]{}", b) >= 0
}

// guard passes on the bytes of a client that did not start with a complete request line and ends the connection if they
// become an HTTP request after all: its headers would reach the app unchecked.
type guard struct {
	source io.Reader
	seen   []byte
	done   bool
}

func (g *guard) Read(p []byte) (int, error) {
	n, err := g.source.Read(p)
	if g.done {
		return n, err
	}
	g.seen = append(g.seen, p[:n]...)
	switch firstLine(g.seen) {
	case httpLine:
		return 0, errUnchecked
	case oldLine:
		var reserved bool
		if reserved, g.done = oldHeaders(g.seen); reserved {
			return 0, errUnchecked
		}
	case otherLine:
		g.done = true
	}
	if g.done = g.done || len(g.seen) > guardLimit; g.done {
		g.seen = nil
	}
	return n, err
}

// oldHeaders looks at the lines after an HTTP/0.9 request line as Python's http.server does: they are headers until a
// blank line or one that is no header.
func oldHeaders(data []byte) (reserved, done bool) {
	text := strings.TrimLeftFunc(string(asLatin1(data)), blank)
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	for i, line := range lines[1:] {
		name, _, header := strings.Cut(line, ":")
		if header && connectorprotocol.ReservedHeader(name) {
			return true, true
		}
		continued := strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "From ")
		if i < len(lines)-2 && !continued && (!header || strings.ContainsAny(name, " \t")) {
			return false, true
		}
	}
	return false, false
}

// appHost stands for the app in a request's URL; the transport dials it whatever the name.
const appHost = "app"

// serveHTTP answers one client connection, HTTP/1 or cleartext HTTP/2, from the app. Bodies are streamed and upgraded
// connections (WebSocket) are joined. The request the app gets is written anew from the parsed one, so the app cannot
// read another request in the client's bytes than the one that was checked.
func serveHTTP(ctx context.Context, client net.Conn, held []byte, app net.Conn, dial func(context.Context) (net.Conn, error), who Visitor) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	first := make(chan net.Conn, 1)
	first <- app
	connect := func(ctx context.Context) (net.Conn, error) {
		select {
		case app := <-first:
			return app, nil
		default:
			return dial(ctx)
		}
	}
	transport := &http.Transport{
		DialContext:        func(ctx context.Context, _, _ string) (net.Conn, error) { return connect(ctx) },
		DisableCompression: true, IdleConnTimeout: appIdle, ExpectContinueTimeout: time.Second, Protocols: new(http.Protocols),
		// A request that names another host is for an app that is a proxy itself: it gets the whole URL, as it was sent.
		Proxy: func(r *http.Request) (*url.URL, error) {
			if r.URL.Host == appHost {
				return nil, nil
			}
			return &url.URL{Scheme: "http", Host: appHost}, nil
		},
	}
	defer transport.CloseIdleConnections()
	held = bytes.TrimLeftFunc(held, blank)
	if bytes.HasPrefix(held, []byte("PRI ")) {
		transport.Protocols.SetUnencryptedHTTP2(true)
	} else {
		transport.Protocols.SetHTTP1(true)
	}
	quiet := log.New(io.Discard, "", 0)
	proxy := &httputil.ReverseProxy{
		Transport: proxyChallenge{transport}, FlushInterval: -1, ErrorLog: quiet,
		Rewrite: func(p *httputil.ProxyRequest) { rewrite(p, who) },
		ModifyResponse: func(response *http.Response) error {
			moveHeader(response.Header, keptChallenge, "Proxy-Authenticate")
			return nil
		},
		// The app gave no answer: neither does this, as when the bytes passed through.
		ErrorHandler: func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) },
	}
	closed := make(chan struct{})
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	server := &http.Server{
		Protocols: protocols, ErrorLog: quiet, ReadHeaderTimeout: requestPause, IdleTimeout: 2 * time.Minute, DisableGeneralOptionsHandler: true,
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodConnect:
				serveConnect(ctx, w, r, connect)
			case r.URL.IsAbs() && r.URL.Scheme != "http":
				http.Error(w, "unsupported request URL", http.StatusBadRequest)
			default:
				_ = http.NewResponseController(w).EnableFullDuplex()
				w.Header()["Date"], w.Header()["Content-Type"] = nil, nil // only what the app sends
				proxy.ServeHTTP(w, r)
			}
		}),
	}
	connection := &conn{Conn: client, reader: io.MultiReader(bytes.NewReader(held), client), closed: sync.OnceFunc(func() { close(closed) })}
	err := server.Serve(&oneConn{conn: connection, closed: closed})
	select {
	case app := <-first: // no request came through
		_ = app.Close()
	default:
	}
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// rewrite makes the app's request the client's own, except for the Paperboat-* headers.
func rewrite(p *httputil.ProxyRequest, who Visitor) {
	// ReverseProxy drops these; here the other side of the connection is the hop they are for.
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Proxy-Authorization"} {
		if values, ok := p.In.Header[name]; ok {
			p.Out.Header[name] = values
		}
	}
	p.Out.URL.RawQuery = p.In.URL.RawQuery
	Strip(p.Out.Header)
	// After an upgrade the bytes pass unread. HTTP/2 would carry requests of its own, so it is not offered to the app,
	// which then answers in HTTP/1.
	for _, protocol := range strings.Split(strings.Join(p.In.Header["Upgrade"], ","), ",") {
		if protocol = strings.ToLower(strings.TrimSpace(protocol)); strings.HasPrefix(protocol, "h2") || strings.HasPrefix(protocol, "http") {
			p.Out.Header.Del("Connection")
			p.Out.Header.Del("Upgrade")
			p.Out.Header.Del("Http2-Settings")
		}
	}
	p.Out.Trailer = nil
	if p.In.Trailer != nil && p.Out.Body != nil {
		p.Out.Trailer = http.Header{}
		for name := range p.In.Trailer {
			if !connectorprotocol.ReservedHeader(name) {
				p.Out.Trailer[name] = nil
			}
		}
		p.Out.Body = &trailerBody{ReadCloser: p.Out.Body, in: p.In, out: p.Out.Trailer}
	}
	if !p.In.URL.IsAbs() { // else it is for a proxy, which would send who to a stranger
		p.Out.URL.Scheme, p.Out.URL.Host = "http", appHost
		who.Set(p.Out.Header)
	}
}

// trailerBody copies the announced trailers, known once the body has been read, to the app's request.
type trailerBody struct {
	io.ReadCloser
	in  *http.Request
	out http.Header
}

func (b *trailerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		for name := range b.out {
			b.out[name] = b.in.Trailer[name]
		}
	}
	return n, err
}

// proxyChallenge keeps a proxy app's Proxy-Authenticate header, which ReverseProxy drops, under another name until
// ModifyResponse.
type proxyChallenge struct{ http.RoundTripper }

const keptChallenge = "Paperboat-Proxy-Authenticate"

func (t proxyChallenge) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.RoundTripper.RoundTrip(r)
	if err == nil {
		moveHeader(response.Header, "Proxy-Authenticate", keptChallenge)
	}
	return response, err
}

func moveHeader(header http.Header, from, to string) {
	if values, ok := header[from]; ok {
		delete(header, from)
		header[to] = values
	}
}

// serveConnect passes a CONNECT request to an app that is a proxy. What follows the app's yes is again a connection
// whose requests may not name a visitor: an app that is no proxy could take it for its own next request.
func serveConnect(ctx context.Context, w http.ResponseWriter, r *http.Request, connect func(context.Context) (net.Conn, error)) {
	if r.ProtoMajor != 1 {
		http.Error(w, "CONNECT needs HTTP/1.1", http.StatusNotImplemented)
		return
	}
	app, err := connect(ctx)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	defer app.Close()
	stop := context.AfterFunc(r.Context(), func() { _ = app.Close() }) // until the hijack
	defer stop()
	request := r.Clone(ctx)
	Strip(request.Header)
	if _, ok := request.Header["User-Agent"]; !ok {
		request.Header.Set("User-Agent", "") // else Go adds its own
	}
	reader := bufio.NewReader(app)
	if request.Write(app) != nil {
		panic(http.ErrAbortHandler)
	}
	response, err := http.ReadResponse(reader, r)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		for name, values := range response.Header {
			w.Header()[name] = values
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
		return
	}
	stop()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	defer client.Close()
	if _, err := fmt.Fprintf(client, "HTTP/1.1 %s\r\n", response.Status); err != nil || response.Header.Write(client) != nil {
		return
	}
	if _, err := io.WriteString(client, "\r\n"); err != nil {
		return
	}
	_ = Serve(ctx, &conn{Conn: client, reader: buffered.Reader}, &conn{Conn: app, reader: reader}, func(context.Context) (net.Conn, error) {
		return nil, errors.New("a proxy's connection cannot be opened again")
	}, Visitor{})
}

// oneConn is a listener with one connection; it ends when that connection is closed.
type oneConn struct {
	conn   net.Conn
	closed <-chan struct{}
}

func (l *oneConn) Accept() (net.Conn, error) {
	if accepted := l.conn; accepted != nil {
		l.conn = nil
		return accepted, nil
	}
	<-l.closed
	return nil, net.ErrClosed
}

func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return &net.TCPAddr{} }

// conn is a connection with its own reader (bytes taken from it earlier come first) and a hook for its end.
type conn struct {
	net.Conn
	reader io.Reader
	closed func()
}

func (c *conn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func (c *conn) Close() error {
	if c.closed != nil {
		defer c.closed()
	}
	return c.Conn.Close()
}

func (c *conn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}

// Join copies both ways between two connections until both directions end; a failure in one closes both.
func Join(left, right net.Conn) error {
	results := make(chan error, 2)
	var once sync.Once
	closeBoth := func() { once.Do(func() { _ = left.Close(); _ = right.Close() }) }
	copyOne := func(destination, source net.Conn) {
		defer safego.Report()
		_, err := io.Copy(destination, source)
		if err == nil {
			if closer, ok := destination.(interface{ CloseWrite() error }); ok {
				err = closer.CloseWrite()
			} else {
				closeBoth()
			}
		}
		// Record the primary failure before closing the other direction can
		// produce a secondary closed-connection error.
		results <- err
		if err != nil {
			closeBoth()
		}
	}
	go copyOne(left, right)
	go copyOne(right, left)
	return errors.Join(<-results, <-results)
}
