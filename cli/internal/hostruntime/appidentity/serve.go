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
		var source *http.Request
		var body io.Reader
		if source, body, held = openSource(held, client); source != nil {
			return serveSource(client, body, app, source, who)
		}
		return serveHTTP(ctx, client, held, app, dial, who)
	}
	return Join(
		&conn{Conn: client, reader: newGuard(io.MultiReader(bytes.NewReader(held), client))},
		&conn{Conn: app, reader: io.MultiReader(bytes.NewReader(greeting), app)})
}

// openSource reads the head of a request that is followed by a stream of no stated length, which no HTTP server reads as a
// body: an Icecast source, SOURCE or, since 2.4, PUT with "Expect: 100-continue". It returns nil and the bytes it
// read when this is another request.
func openSource(held []byte, client net.Conn) (*http.Request, io.Reader, []byte) {
	method, _, _ := bytes.Cut(bytes.TrimLeft(held, " \t\r\n"), []byte(" "))
	if string(method) != "SOURCE" && string(method) != http.MethodPut {
		return nil, nil, held
	}
	var read bytes.Buffer
	_ = client.SetReadDeadline(time.Now().Add(requestPause))
	reader := bufio.NewReader(io.TeeReader(io.MultiReader(bytes.NewReader(bytes.TrimLeft(held, " \t\r\n")), io.LimitReader(client, holdLimit)), &read))
	r, err := http.ReadRequest(reader)
	_ = client.SetReadDeadline(time.Time{})
	if err != nil || r.ProtoMajor != 1 || !strings.HasPrefix(r.RequestURI, "/") || strings.ContainsAny(r.Host, "\r\n\x00") ||
		len(r.TransferEncoding) > 0 || r.Header["Content-Length"] != nil ||
		r.Method == http.MethodPut && !strings.EqualFold(r.Header.Get("Expect"), "100-continue") {
		return nil, nil, read.Bytes()
	}
	ahead, _ := reader.Peek(reader.Buffered())
	return r, io.MultiReader(bytes.NewReader(ahead), client), nil
}

// serveSource passes such a request on with its head written anew, and joins the rest. An app that reads no stream there
// could take what follows for its next request, so that is watched as after any other first line.
func serveSource(client net.Conn, body io.Reader, app net.Conn, r *http.Request, who Visitor) error {
	Strip(r.Header)
	who.Set(r.Header)
	if r.Host != "" {
		r.Header.Set("Host", r.Host)
	}
	var head bytes.Buffer
	fmt.Fprintf(&head, "%s %s %s\r\n", r.Method, r.RequestURI, r.Proto)
	_ = r.Header.Write(&head)
	head.WriteString("\r\n")
	if _, err := app.Write(head.Bytes()); err != nil {
		return err
	}
	return Join(&conn{Conn: client, reader: newGuard(body)}, app)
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
)

// firstLine says what a client's first bytes are, as soon as they show it. It may call a disguised request otherLine:
// guard watches what passes as that.
func firstLine(data []byte) lineKind {
	words, inWord, word := 0, false, []byte(nil)
	for _, b := range data {
		switch {
		case b == ' ' || b == '\t':
			inWord = false
		case b == '\r' || b == '\n':
			if words > 1 && isVersion(word) {
				return httpLine
			}
			if words > 0 {
				return otherLine
			}
		case b < ' ' || b == 0x7f || words <= 1 && (words == 0 || inWord) && notToken(b):
			return otherLine
		default:
			if !inWord {
				words, inWord, word = words+1, true, nil
			}
			word = append(word, b)
		}
	}
	return unfinished
}

func isVersion(word []byte) bool {
	return len(word) >= 5 && strings.EqualFold(string(word[:5]), "http/")
}

// notToken reports a byte no HTTP method has.
func notToken(b byte) bool {
	return b <= ' ' || b >= 0x7f || strings.IndexByte("\"(),/:;<=>?@[\\]{}", b) >= 0
}

// guard passes on the bytes of a client that did not begin with a plain HTTP request. Its first line is read as each
// server we know would read it, with three ends:
//   - a line with an HTTP version, sent slowly or in disguise, ends the connection;
//   - a line some server takes for a request all the same keeps its connection, but no later line of it may begin with the
//     name of a Paperboat-* header and a colon, which is how a header, of this or a later request, begins;
//   - after any other line a server has to answer 400 and close (RFC 9112), so what follows passes unread.
type guard struct {
	source io.Reader
	next   func(byte) error // what the next byte is part of; nil once the rest passes unread

	prefix int // bytes of proxyPreface seen
	size   int // what is left of the block after it
	first  requestLine
	crlf   crlfLine
	jdk    jdkLine
	watch  bool   // some server takes the first line for a request
	begun  bool   // a line that may still be a header has begun
	name   []byte // its first bytes
}

func newGuard(source io.Reader) *guard {
	g := &guard{source: source}
	g.next = g.preface
	return g
}

func (g *guard) Read(p []byte) (int, error) {
	n, err := g.source.Read(p)
	for i := 0; i < n && g.next != nil; i++ {
		if refused := g.next(p[i]); refused != nil {
			return 0, refused
		}
	}
	return n, err
}

// proxyPreface begins a PROXY protocol version 2 block; four bytes with its length and the block itself follow.
const proxyPreface = "\r\n\r\n\x00\r\nQUIT\n"

func (g *guard) preface(b byte) error {
	switch {
	case g.prefix < len(proxyPreface):
		if b != proxyPreface[g.prefix] {
			g.next = g.line
			for i := 0; i < g.prefix; i++ {
				_ = g.line(proxyPreface[i]) // holds no request
			}
			return g.line(b)
		}
	case g.prefix >= len(proxyPreface)+2:
		g.size = g.size<<8 | int(b)
	}
	if g.prefix++; g.prefix == len(proxyPreface)+4 {
		if g.next = g.block; g.size == 0 {
			g.next = g.line
		}
	}
	return nil
}

func (g *guard) block(byte) error {
	if g.size--; g.size == 0 {
		g.next = g.line
	}
	return nil
}

func (g *guard) line(b byte) error {
	if err := g.header(b); err != nil {
		return err
	}
	if !g.jdk.ended && g.jdk.read(b) {
		g.watch = true
	}
	if !g.crlf.ended {
		if err := g.crlf.read(b); err != nil {
			return err
		}
	}
	if !g.first.ended {
		if err := g.first.read(b); err != nil {
			return err
		}
		proxy := string(g.first.command) == "PROXY"
		if g.first.ended && (proxy || g.first.request()) {
			g.watch, g.begun, g.name = true, true, g.name[:0]
		}
		if g.first.ended && proxy { // a PROXY preface, version 1, or a method of that name: the next line may be the first
			g.first, g.crlf, g.jdk = requestLine{}, crlfLine{}, jdkLine{}
		}
	}
	if g.first.ended && g.crlf.ended && g.jdk.ended {
		if g.next = nil; g.watch {
			g.next = g.header
		}
	}
	return nil
}

// header refuses a line that begins with the name of a Paperboat-* header, once the connection is watched.
func (g *guard) header(b byte) error {
	switch {
	case !g.watch:
	case b == '\r' || b == '\n':
		g.begun, g.name = true, g.name[:0]
	case !g.begun || len(g.name) == 0 && blank(b):
	case b == ':':
		if g.begun = false; connectorprotocol.ReservedHeader(string(g.name)) {
			return errUnchecked
		}
	case len(g.name) < len("paperboat-"):
		g.name = append(g.name, b)
	}
	return nil
}

// requestLine reads a first line as the most lenient of the common servers do. Python splits it at any white space, a
// bare CR included, and takes any method; Node.js and PHP take RTSP and ICE versions, or none; Perl's HTTP::Daemon ignores
// what follows the version; others skip blank lines before it.
type requestLine struct {
	ended   bool
	words   int
	inWord  bool
	spaced  int    // words as waitress divides them: at the space alone
	gap     bool   // a space came after the last of those
	binary  bool   // the first word holds a character no method has
	target  bool   // a later word could be a path, a URL or "*"
	version bool   // the third word names an HTTP version
	word    []byte // the first bytes of the last word
	command []byte // and of the first
}

func (l *requestLine) read(b byte) error {
	if b == ' ' {
		l.gap = true
	} else if (b < '\t' || b > '\r') && (l.gap || l.spaced == 0) {
		l.spaced, l.gap = l.spaced+1, false
	}
	if !blank(b) {
		if !l.inWord {
			l.words, l.inWord, l.word = l.words+1, true, l.word[:0]
			l.target = l.target || l.words > 1 && b == '*'
		}
		if len(l.word) < len("CONNECT")+1 {
			l.word = append(l.word, b)
		}
		if l.words == 1 {
			l.command = append(l.command[:0], l.word...)
			l.binary = l.binary || notToken(b)
		}
		l.target = l.target || l.words > 1 && b == '/'
		l.version = l.version || l.words == 3 && isVersion(l.word)
		return nil
	}
	l.inWord = false
	if (b == '\r' || b == '\n') && l.words > 1 && (isVersion(l.word) || l.version) {
		return errUnchecked
	}
	l.ended = b == '\n' && (l.words > 0 || l.spaced == 2)
	return nil
}

// request reports whether a server might read headers after this line, which names no HTTP version. Python and waitress
// do after a common method, whatever follows it, and waitress after any two words ("FOO x"), whatever is in them: an app
// that takes every method then answers. So an SMTP client ("EHLO x") is watched too, and may not send such a line.
func (l *requestLine) request() bool {
	return l.spaced == 2 || !l.binary && (l.target || l.words > 1 || slices.Contains(commonMethods, string(l.command)))
}

// crlfLine reads a first line as gunicorn does: only CRLF ends it, so a line feed may be in it. Version 23 divides it at
// single spaces, version 21 at any ASCII white space. It is over once both know their third word.
type crlfLine struct {
	ended  bool
	cr     bool // the last byte was CR
	words  int
	inWord bool
	word   []byte // the first bytes of the third word
	spaces int
	part   []byte // the first bytes after the second space
}

func (l *crlfLine) read(b byte) error {
	if l.cr && b == '\n' {
		*l = crlfLine{ended: l.words > 0} // an empty line does not count
		return nil
	}
	l.cr = b == '\r'
	space := b == ' ' || b >= '\t' && b <= '\r'
	if !space && !l.inWord {
		l.words++
	}
	l.inWord = !space
	if l.words == 3 && !space && len(l.word) < len("HTTP/") {
		l.word = append(l.word, b)
	}
	if b == ' ' {
		l.spaces++
	} else if l.spaces == 2 && len(l.part) < len("HTTP/") {
		l.part = append(l.part, b)
	}
	if isVersion(l.word) || isVersion(l.part) {
		return errUnchecked
	}
	l.ended = (l.words > 3 || l.words == 3 && (space || len(l.word) == len("HTTP/"))) && (l.spaces > 2 || len(l.part) == len("HTTP/"))
	return nil
}

// jdkLine reads a first line as the JDK's own web server does (jdk-21-ga, sun.net.httpserver Request.readLine and
// ServerImpl): only CRLF ends it and only spaces divide it, so its method may hold a line feed or anything else, and it
// takes any version.
type jdkLine struct {
	ended    bool
	empty    int  // 1 after a CR that may end an empty line, which is skipped; 2 once there is a method
	cr       bool // the last byte was a CR that an LF may complete
	inTarget bool
	size     int // of the target
	colon    bool
	path     bool
}

// read reports true at the byte that makes the line a request.
func (l *jdkLine) read(b byte) bool {
	crlf := l.cr && b == '\n'
	l.cr = b == '\r' && !l.cr // the JDK takes a second CR as an ordinary character
	switch {
	case crlf && l.empty == 1:
		l.empty = 0
	case crlf:
		l.ended = true
	case !l.inTarget:
		if l.empty++; b != '\r' || l.empty > 2 {
			l.empty = 2
		}
		l.inTarget = b == ' '
	case b == ' ':
		l.ended = true
		return l.path
	case b < ' ' || b == 0x7f: // no URI holds it
		l.ended = true
	default:
		l.path = l.path || b == '/' && (l.size == 0 || l.colon)
		l.colon = l.colon || b == ':'
		l.size++
	}
	return false
}

// blank reports what Python counts as white space among the characters of Latin-1.
func blank(b byte) bool {
	return b == ' ' || b >= '\t' && b <= '\r' || b >= 0x1c && b <= 0x1f || b == 0x85 || b == 0xa0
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
	held = bytes.TrimLeft(held, " \t\r\n")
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
	connection := &patientConn{closed: closed, wake: make(chan struct{}),
		conn: conn{Conn: client, reader: io.MultiReader(bytes.NewReader(held), client), closed: sync.OnceFunc(func() { close(closed) })}}
	server.ConnState = func(_ net.Conn, state http.ConnState) { connection.setBusy(state == http.StateActive) }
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

// halfClosedWait is how long a client that closed its sending side is waited on after the last bytes of its answer: it
// looks the same as one that has gone. A variable for tests.
var halfClosedWait = 30 * time.Second

// patientConn keeps the end of the client's sending side from http.Server while it answers a request: the server takes it
// for a client that has gone and cancels the request, but such a client (`printf ... | nc`) may be waiting for the answer.
type patientConn struct {
	conn
	closed <-chan struct{}
	ended  time.Time // when the client's side ended; only Read uses it, one at a time

	mu       sync.Mutex
	busy     bool
	wrote    time.Time
	deadline time.Time
	wake     chan struct{} // closed when busy or deadline changes
}

func (c *patientConn) Read(p []byte) (int, error) {
	if c.ended.IsZero() {
		n, err := c.conn.Read(p)
		if err != io.EOF {
			return n, err
		}
		if c.ended = time.Now(); n > 0 {
			return n, nil
		}
	}
	for {
		c.mu.Lock()
		busy, deadline, wake, until := c.busy, c.deadline, c.wake, c.ended
		if c.wrote.After(until) {
			until = c.wrote
		}
		c.mu.Unlock()
		until = until.Add(halfClosedWait)
		now := time.Now()
		if !busy || !until.After(now) {
			return 0, io.EOF
		}
		if !deadline.IsZero() {
			if !deadline.After(now) {
				return 0, os.ErrDeadlineExceeded
			}
			if deadline.Before(until) {
				until = deadline
			}
		}
		timer := time.NewTimer(until.Sub(now))
		select {
		case <-timer.C:
		case <-wake:
		case <-c.closed:
			timer.Stop()
			return 0, net.ErrClosed
		}
		timer.Stop()
	}
}

func (c *patientConn) Write(p []byte) (int, error) {
	n, err := c.conn.Write(p)
	c.mu.Lock()
	c.wrote = time.Now()
	c.mu.Unlock()
	return n, err
}

func (c *patientConn) setBusy(busy bool) { c.change(func() { c.busy = busy }) }

func (c *patientConn) SetReadDeadline(t time.Time) error {
	c.change(func() { c.deadline = t })
	return c.conn.SetReadDeadline(t)
}

func (c *patientConn) SetDeadline(t time.Time) error {
	c.change(func() { c.deadline = t })
	return c.conn.SetDeadline(t)
}

func (c *patientConn) change(set func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	set()
	close(c.wake)
	c.wake = make(chan struct{})
}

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
