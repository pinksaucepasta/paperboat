package privatetunnelproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
)

type lanTestSource struct {
	mu     sync.Mutex
	routes lanroute.Routes
	err    error // routes error
	refuse map[string]error
	opened []string
	serve  func(net.Conn) // the far end of each opened stream; echo when nil
}

func (s *lanTestSource) LANRoutes(context.Context) (lanroute.Routes, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routes, s.err
}

func (s *lanTestSource) OpenLAN(_ context.Context, host string, port uint16) (net.Conn, error) {
	authority := net.JoinHostPort(host, strconv.Itoa(int(port)))
	s.mu.Lock()
	s.opened = append(s.opened, authority)
	err, serve := s.refuse[host], s.serve
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		if serve != nil {
			serve(server)
			return
		}
		_, _ = io.Copy(server, server)
	}()
	return client, nil
}

func (s *lanTestSource) openedHosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.opened...)
}

func startLANProxy(t *testing.T, lan LANSource, leases ...AccessRoute) *AccessProxy {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	config := AccessProxyConfig{Source: &accessTestSource{routes: leases}}
	if lan != nil {
		config.LAN = lan
	}
	proxy, err := StartAccessProxy(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	return proxy
}

// connect sends CONNECT authority and returns the status, the connection and its reader.
func connect(t *testing.T, proxy *AccessProxy, authority string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	connection, err := net.Dial("tcp4", proxy.ProxyAddress)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	if _, err := io.WriteString(connection, "CONNECT "+authority+" HTTP/1.1\r\nHost: "+authority+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, connection, reader
}

func TestRenderPACPutsTheExitRuleAfterLeases(t *testing.T) {
	leases := []AccessRoute{{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"}}
	payload, err := renderPAC("127.0.0.1:9", leases, lanroute.Routes{Exit: "  if (!isPlainHostName(host)) return proxy;\n"})
	if err != nil {
		t.Fatal(err)
	}
	text, at := string(payload), 0
	for _, line := range []string{
		`var proxy = "PROXY 127.0.0.1:9";`,
		`if (host === "app.tunnel.example.test") return "PROXY 127.0.0.1:9";`,
		`if (!isPlainHostName(host)) return proxy;`,
		`return 'DIRECT';`,
	} {
		next := strings.Index(text[at:], line)
		if next < 0 {
			t.Fatalf("PAC missing or out of order %q:\n%s", line, text)
		}
		at += next + len(line)
	}
	// A rule too large for the PAC never costs the temporary tunnels theirs, and never lets the rest go direct.
	payload, err = renderPAC("127.0.0.1:9", leases, lanroute.Routes{Exit: strings.Repeat("  // x\n", maximumLANPACBytes)})
	if err != nil || !strings.Contains(string(payload), "app.tunnel.example.test") || strings.Contains(string(payload), "// x") || !strings.Contains(string(payload), "\n  return proxy;\n") {
		t.Fatalf("%v: %d bytes", err, len(payload))
	}
}

// So many temporary tunnels that the exit rule no longer fits the PAC give way: the rule sends their names to the proxy too.
func TestRenderPACKeepsTheExitRuleOverLeases(t *testing.T) {
	leases := make([]AccessRoute, 1000)
	for i := range leases {
		leases[i] = AccessRoute{MatchType: AccessMatchExact, Hostname: fmt.Sprintf("app-%d.tunnel.example.test", i)}
	}
	for exit, want := range map[string]string{"": "app-999.tunnel", "  return proxy; // exit\n": "// exit"} {
		payload, err := renderPAC("127.0.0.1:9", leases, lanroute.Routes{Exit: exit})
		if err != nil || !strings.Contains(string(payload), want) || exit != "" && len(payload) > maximumPACBytes || !strings.HasSuffix(string(payload), "return 'DIRECT';\n}\n") {
			t.Fatalf("exit %q: %d bytes, %v", exit, len(payload), err)
		}
	}
}

// Choosing an exit node, or turning it off, takes effect while the tunnel list cannot be read.
func TestExitChangesWhileLeasesCannotBeRead(t *testing.T) {
	source := &accessTestSource{routes: []AccessRoute{{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"}}}
	lan := &lanTestSource{}
	proxy, err := StartAccessProxy(t.Context(), AccessProxyConfig{Source: source, LAN: lan})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	url, err := proxy.publishPAC(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	source.mu.Lock()
	source.snapshot = ErrAccessTemporarilyUnavailable
	source.mu.Unlock()
	for _, exit := range []string{"  return proxy; // exit\n", ""} {
		lan.mu.Lock()
		lan.routes = lanroute.Routes{Exit: exit}
		lan.mu.Unlock()
		if url, err = proxy.publishPAC(t.Context(), url); err != nil {
			t.Fatalf("exit %q: %v", exit, err)
		}
		if body := readServicePAC(t, url); !strings.Contains(body, "app.tunnel.example.test") || strings.Contains(body, "// exit") != (exit != "") {
			t.Fatalf("exit %q: %s", exit, body)
		}
		if _, err := proxy.publishPAC(t.Context(), url); err == nil {
			t.Fatal("an unchanged rule hides that the list cannot be read")
		}
	}
}

func TestConnectRoutesLANHostsOnAnyPortAndStreamsBytes(t *testing.T) {
	lan := &lanTestSource{}
	proxy := startLANProxy(t, lan)
	for _, authority := range []string{"nas.home.example.test:22", "192.168.3.4:8443", "[fd00:1::5]:80", "[::ffff:192.168.3.4]:5432"} {
		status, connection, reader := connect(t, proxy, authority)
		if status != http.StatusOK {
			t.Fatalf("%s: status=%d", authority, status)
		}
		if _, err := connection.Write([]byte("canary")); err != nil {
			t.Fatal(err)
		}
		echo := make([]byte, 6)
		if _, err := io.ReadFull(reader, echo); err != nil || string(echo) != "canary" {
			t.Fatalf("%s: echo=%q err=%v", authority, echo, err)
		}
	}
	want := []string{"nas.home.example.test:22", "192.168.3.4:8443", "[fd00:1::5]:80", "192.168.3.4:5432"}
	if got := lan.openedHosts(); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("opened %v, want %v", got, want)
	}
}

func TestConnectRefusals(t *testing.T) {
	lan := &lanTestSource{refuse: map[string]error{
		"example.org":            &lanroute.Refusal{Err: lanroute.ErrNotRouted, Message: "example.org is not routed."},
		"nas.home.example.test":  &lanroute.Refusal{Err: lanroute.ErrNoAccess, Message: "No access to port 9999 of nas.home.example.test: an access rule must allow it."},
		"tv.home.example.test":   &lanroute.Refusal{Err: lanroute.ErrNotAnswering, Message: "Nothing is answering on port 81 of tv.home.example.test."},
		"down.home.example.test": lanroute.ErrUnavailable,
	}}
	proxy := startLANProxy(t, lan, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"})
	cases := map[string]int{
		"example.org:443":            http.StatusForbidden,
		"nas.home.example.test:9999": http.StatusForbidden,
		"tv.home.example.test:81":    http.StatusBadGateway,
		"down.home.example.test:22":  http.StatusServiceUnavailable,
		"app.tunnel.example.test:80": http.StatusBadRequest, // tunnel hosts keep their HTTPS-only rule
		"192.168.1.1:0":              http.StatusBadRequest,
		"192.168.1.1:022":            http.StatusBadRequest,
		"[fe80::1%eth0]:22":          http.StatusBadRequest,
		"user@host.example.test:22":  http.StatusBadRequest,
	}
	for authority, want := range cases {
		if status, _, _ := connect(t, proxy, authority); status != want {
			t.Errorf("CONNECT %s: status=%d want %d", authority, status, want)
		}
	}
	for _, opened := range lan.openedHosts() {
		if strings.HasPrefix(opened, "app.tunnel") || strings.Contains(opened, ":0") {
			t.Fatalf("a refused request reached the LAN table: %s", opened)
		}
	}
	// The tunnel route itself is unchanged: :443 opens through the temporary tunnel source, never the LAN table.
	if status, _, _ := connect(t, proxy, "app.tunnel.example.test:443"); status != http.StatusOK {
		t.Fatalf("temporary tunnel CONNECT status=%d", status)
	}
	for _, opened := range lan.openedHosts() {
		if strings.HasPrefix(opened, "app.tunnel") {
			t.Fatalf("tunnel host went to the LAN table")
		}
	}
}

func TestWithoutLANTheProxyKeepsItsLeaseOnlyRules(t *testing.T) {
	proxy := startLANProxy(t, nil, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"})
	for authority, want := range map[string]int{
		"nas.home.example.test:22":  http.StatusBadRequest,
		"nas.home.example.test:443": http.StatusForbidden,
		"192.168.1.1:443":           http.StatusForbidden,
	} {
		if status, _, _ := connect(t, proxy, authority); status != want {
			t.Errorf("CONNECT %s: status=%d want %d", authority, status, want)
		}
	}
	request, _ := http.NewRequest(http.MethodGet, "http://nas.home.example.test/", nil)
	response, err := (&http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: proxy.ProxyAddress})}}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("absolute GET without LAN: status=%d", response.StatusCode)
	}
}

func TestAbsoluteURIRequestsGoThroughALANStream(t *testing.T) {
	lan := &lanTestSource{refuse: map[string]error{"example.org": &lanroute.Refusal{Err: lanroute.ErrNotRouted, Message: "example.org is not routed."}}}
	lan.serve = func(conn net.Conn) {
		request, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, request.Body) // closing before it is read fails the proxy's write
		body := request.Method + " " + request.RequestURI + " host=" + request.Host + " cookie=" + request.Header.Get("Cookie") + " proxyauth=" + request.Header.Get("Proxy-Authorization")
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\nConnection: close\r\n\r\n"+body)
	}
	proxy := startLANProxy(t, lan)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: proxy.ProxyAddress})}}

	request, _ := http.NewRequest(http.MethodPost, "http://192.168.1.1:8080/login?next=%2F", strings.NewReader("form"))
	request.Header.Set("Cookie", "session=router")
	request.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "POST /login?next=%2F host=192.168.1.1:8080 cookie=session=router proxyauth=" {
		t.Fatalf("status=%d body=%q", response.StatusCode, body)
	}
	if got := lan.openedHosts(); len(got) != 1 || got[0] != "192.168.1.1:8080" {
		t.Fatalf("opened %v", got)
	}

	response, err = client.Get("http://nas.home.example.test/")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if got := lan.openedHosts(); response.StatusCode != http.StatusOK || got[len(got)-1] != "nas.home.example.test:80" {
		t.Fatalf("default port: status=%d opened %v", response.StatusCode, got)
	}

	lan.mu.Lock()
	lan.refuse["printer.home.example.test"] = &lanroute.Refusal{Err: lanroute.ErrNoAccess, Message: "No access to port 631 of printer.home.example.test: an access rule must allow it."}
	lan.refuse["tv.home.example.test"] = &lanroute.Refusal{Err: lanroute.ErrNotAnswering, Message: "Nothing is answering on port 8008 of tv.home.example.test."}
	lan.mu.Unlock()
	for target, want := range map[string]struct {
		status int
		text   string
	}{
		"http://printer.home.example.test:631/": {http.StatusForbidden, "No access to port 631 of printer.home.example.test"},
		"http://tv.home.example.test:8008/":     {http.StatusBadGateway, "Nothing is answering on port 8008 of tv.home.example.test."},
	} {
		response, err = client.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		body, _ = io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != want.status || !strings.Contains(string(body), want.text) {
			t.Fatalf("%s: status=%d body=%q", target, response.StatusCode, body)
		}
	}

	response, err = client.Get("http://example.org/")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("unrouted absolute GET: status=%d", response.StatusCode)
	}
}

// Safari asks an HTTP proxy for the WebSocket of a plain page with ws://, not with CONNECT.
func TestAWebSocketAskedForWithItsSchemeGoesThrough(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		if kind, message, err := conn.Read(r.Context()); err == nil {
			_ = conn.Write(r.Context(), kind, append([]byte(r.Host+" "), message...))
		}
	}))
	defer site.Close()
	lan := &lanTestSource{serve: func(conn net.Conn) {
		remote, err := net.Dial("tcp", site.Listener.Addr().String())
		if err != nil {
			return
		}
		go func() { _, _ = io.Copy(remote, conn); _ = remote.Close() }()
		_, _ = io.Copy(conn, remote)
	}}
	proxy := startLANProxy(t, lan)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// The client writes its request as Safari does: to the proxy, with the whole address.
	client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		conn, err := net.Dial("tcp", proxy.ProxyAddress)
		if err != nil {
			return nil, err
		}
		r.URL.Scheme = "ws"
		if err := r.WriteProxy(conn); err != nil {
			return nil, err
		}
		buffered := bufio.NewReader(conn)
		response, err := http.ReadResponse(buffered, r)
		if err == nil {
			response.Body = struct {
				io.Reader
				io.WriteCloser
			}{buffered, conn}
		}
		return response, err
	})}
	socket, _, err := websocket.Dial(ctx, "ws://nas.home.example.test:8080/socket", &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.CloseNow()
	if err := socket.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, got, err := socket.Read(ctx); err != nil || string(got) != "nas.home.example.test:8080 hello" {
		t.Fatalf("%q, %v", got, err)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAbsoluteURIForALeaseHostIsRefused(t *testing.T) {
	lan := &lanTestSource{}
	proxy := startLANProxy(t, lan, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"})
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: proxy.ProxyAddress})}}
	response, err := client.Get("http://app.tunnel.example.test/")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadRequest || len(lan.openedHosts()) != 0 {
		t.Fatalf("status=%d opened=%v", response.StatusCode, lan.openedHosts())
	}
}

func TestPACServesTheExitRuleAndSurvivesADaemonOutage(t *testing.T) {
	lan := &lanTestSource{routes: lanroute.Routes{Exit: "  return proxy;\n"}}
	proxy := startLANProxy(t, lan, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"})
	read := func() string {
		response, err := http.Get(proxy.PACURL)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("status=%d", response.StatusCode)
		}
		return string(body)
	}
	if text := read(); !strings.Contains(text, "return proxy;") {
		t.Fatalf("PAC:\n%s", text)
	}
	first, err := proxy.publishPAC(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	lan.mu.Lock()
	lan.err = errors.New("daemon restarting")
	lan.mu.Unlock()
	if text := read(); !strings.Contains(text, "return proxy;") || !strings.Contains(text, "app.tunnel.example.test") {
		t.Fatalf("PAC during an outage must keep temporary tunnels and the exit rule (nothing goes direct unseen):\n%s", text)
	}
	if same, err := proxy.publishPAC(context.Background(), first); err != nil || same != first {
		t.Fatalf("an outage published another PAC: %q %q %v", first, same, err)
	}
	lan.mu.Lock()
	lan.err, lan.routes = nil, lanroute.Routes{}
	lan.mu.Unlock()
	second, err := proxy.publishPAC(context.Background(), first)
	if err != nil || second == first {
		t.Fatalf("an exit change must publish a new PAC revision: %q %q %v", first, second, err)
	}
}

// While the tunnel routes cannot be read, the proxy cannot tell a tunnel host from a LAN one: it fails closed.
func TestLANRequestsFailClosedWhileLeaseRoutesAreUnknown(t *testing.T) {
	lan := &lanTestSource{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxy, err := StartAccessProxy(ctx, AccessProxyConfig{Source: &accessTestSource{snapshot: errors.New("signed out")}, LAN: lan})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: proxy.ProxyAddress})}}
	response, err := client.Get("http://app.tunnel.example.test/")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if status, _, _ := connect(t, proxy, "nas.home.example.test:22"); response.StatusCode != http.StatusServiceUnavailable || status != http.StatusServiceUnavailable || len(lan.openedHosts()) != 0 {
		t.Fatalf("GET status=%d CONNECT status=%d opened=%v", response.StatusCode, status, lan.openedHosts())
	}
}

// Once the tunnel list was read, hosts it does not name go on through an exit node in use while the server is away; a
// tunnel's host is still refused.
func TestExitInUseGoesOnWhileTheServerIsAway(t *testing.T) {
	lan, source := &lanTestSource{}, &accessTestSource{routes: []AccessRoute{{MatchType: AccessMatchExact, Hostname: "app.tunnel.example.test"}}}
	proxy, err := StartAccessProxy(t.Context(), AccessProxyConfig{Source: source, LAN: lan})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	if _, err := proxy.publishPAC(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	source.mu.Lock()
	source.snapshot = ErrAccessTemporarilyUnavailable
	source.mu.Unlock()
	if status, _, _ := connect(t, proxy, "new.example.org:443"); status != http.StatusOK {
		t.Fatalf("a new destination: status %d", status)
	}
	if status, _, _ := connect(t, proxy, "app.tunnel.example.test:80"); status == http.StatusOK || len(lan.openedHosts()) != 1 {
		t.Fatalf("a tunnel's host went out: status %d, opened %v", status, lan.openedHosts())
	}
	source.mu.Lock()
	source.snapshot = ErrAccessAuthentication
	source.mu.Unlock()
	if status, _, _ := connect(t, proxy, "new.example.org:443"); status == http.StatusOK {
		t.Fatal("a refused sign-in counts as a server that is away")
	}
}

// exitTestStream is a stream through an exit node, as localapi returns it.
type exitTestStream struct {
	net.Conn
	node string
}

func (s exitTestStream) ExitNode() string { return s.node }

// exitTestSource opens every host through the exit node that is selected.
type exitTestSource struct{ *lanTestSource }

func (s exitTestSource) OpenLAN(ctx context.Context, host string, port uint16) (net.Conn, error) {
	conn, err := s.lanTestSource.OpenLAN(ctx, host, port)
	routes, _ := s.LANRoutes(ctx)
	if err != nil || host == "nas.home.example.test" {
		return conn, err
	}
	return exitTestStream{conn, routes.ExitNode}, nil
}

// Streams of an exit node end after another one is chosen or it is turned off, once browsers could read the new PAC; a
// stream to a published service goes on.
func TestStreamsOfAFormerExitNodeEnd(t *testing.T) {
	lan := exitTestSource{&lanTestSource{routes: lanroute.Routes{Exit: "  return proxy; // exit\n", ExitNode: "personal/a"}}}
	configurator := &accessConfiguratorStub{}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: &accessTestSource{}, LAN: lan}, Configurator: configurator, PollInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	proxy := service.proxy
	open := func(host string) (net.Conn, *bufio.Reader) {
		t.Helper()
		status, conn, reader := connect(t, proxy, host+":443")
		if status != http.StatusOK {
			t.Fatalf("CONNECT %s: %d", host, status)
		}
		return conn, reader
	}
	ended := func(conn net.Conn, reader *bufio.Reader) bool {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err := reader.ReadByte()
		return err != nil && !errors.Is(err, os.ErrDeadlineExceeded)
	}
	url, _ := service.PACURL()
	published, publishedReader := open("nas.home.example.test")
	first, firstReader := open("news.example.org")
	choose := func(routes lanroute.Routes) time.Time {
		lan.mu.Lock()
		defer lan.mu.Unlock()
		lan.routes = routes
		return time.Now()
	}
	changed := choose(lanroute.Routes{Exit: "  return proxy; // exit\n", ExitNode: "personal/b"})
	if !ended(first, firstReader) {
		t.Fatal("a stream goes on through the exit node used before")
	}
	if took := time.Since(changed); took < browserReadsPAC {
		t.Fatalf("ended after %s, before browsers could read the new PAC", took)
	}
	if now, _ := service.PACURL(); now != url {
		t.Fatal("another exit node with the same rule made every browser read its PAC again")
	}
	second, secondReader := open("news.example.org")
	choose(lanroute.Routes{})
	if !ended(second, secondReader) {
		t.Fatal("a stream goes on through the exit node that is turned off")
	}
	if _, err := published.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if b, err := publishedReader.ReadByte(); err != nil || b != 'x' {
		t.Fatalf("a stream to a published service ended too: %v", err)
	}
}

// A browser that still has the PAC from before pb exit off is connected directly; every other refusal stays one, a program
// set to the SOCKS5 address never goes direct, and the direct connections end once an exit node is selected.
func TestBrowserWithTheOldPACGoesDirectOnlyWhenTheExitIsOff(t *testing.T) {
	origin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	go func() {
		for {
			conn, err := origin.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()
	refused := func(reason error) error { return &lanroute.Refusal{Err: reason, Message: "refused"} }
	lan := &lanTestSource{refuse: map[string]error{
		"off.example.org": refused(lanroute.ErrExitOff), "offline.example.org": refused(lanroute.ErrOffline),
		"withdrawn.example.org": refused(lanroute.ErrNoAccess), "unrouted.example.org": refused(lanroute.ErrNotRouted),
		"unknown.example.org": errors.New("the daemon does not answer"),
	}}
	proxy := startLANProxy(t, lan)
	var dialed []string
	proxy.dialDirect = func(ctx context.Context, network, address string) (net.Conn, error) {
		dialed = append(dialed, address)
		return (&net.Dialer{}).DialContext(ctx, network, origin.Addr().String())
	}
	for _, host := range []string{"offline", "withdrawn", "unrouted", "unknown"} {
		if status, _, _ := connect(t, proxy, host+".example.org:443"); status == http.StatusOK || len(dialed) != 0 {
			t.Fatalf("%s: status %d, went direct to %v", host, status, dialed)
		}
	}
	if reply, _ := socksDial(t, proxy.ProxyAddress, socksDomain("off.example.org", 443)); reply == 0 || len(dialed) != 0 {
		t.Fatalf("SOCKS5: reply %d, went direct to %v", reply, dialed)
	}
	status, conn, reader := connect(t, proxy, "off.example.org:443")
	if status != http.StatusOK || len(dialed) != 1 || dialed[0] != "off.example.org:443" {
		t.Fatalf("status %d, direct %v", status, dialed)
	}
	alive := func() error {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write([]byte("x")); err != nil {
			return err
		}
		_, err := reader.ReadByte()
		return err
	}
	proxy.endOtherExits(proxy.readRoutes(t.Context()).ExitNode)
	if err := alive(); err != nil {
		t.Fatalf("a direct connection ended while the exit node is off: %v", err)
	}
	lan.mu.Lock()
	lan.routes = lanroute.Routes{Exit: "  return proxy; // exit\n", ExitNode: "personal/a"}
	lan.mu.Unlock()
	if _, err := proxy.publishPAC(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	proxy.endOtherExits(proxy.readRoutes(t.Context()).ExitNode)
	if alive() == nil {
		t.Fatal("a direct connection goes on after an exit node is selected")
	}
}

// Who reads the PAC of an exit node just turned on is switched, also when there is no tunnel; not at the start of the
// process with one that was on already, and not for the PAC after it is off.
func TestTurningAnExitNodeOnSwitchesThePACsReaders(t *testing.T) {
	on := lanroute.Routes{Exit: "  return proxy;\n", ExitNode: "mch_exit", ExitDirect: []string{"api.example.test"}}
	lan, switched := &lanTestSource{routes: on}, 0
	proxy, err := StartAccessProxy(t.Context(), AccessProxyConfig{Source: &accessTestSource{}, LAN: lan, Switch: func(_ context.Context, client, _ netip.AddrPort, direct []string) error {
		if !client.IsValid() || len(direct) != 1 || direct[0] != "api.example.test" {
			t.Errorf("switch of %v keeping %v", client, direct)
		}
		switched++
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	pac := ""
	for _, step := range []struct {
		routes lanroute.Routes
		want   int
	}{{on, 0}, {lanroute.Routes{}, 0}, {on, 1}, {lanroute.Routes{}, 1}} {
		lan.mu.Lock()
		lan.routes = step.routes
		lan.mu.Unlock()
		if pac, err = proxy.publishPAC(t.Context(), pac); err != nil {
			t.Fatal(err)
		}
		response, err := http.Get(pac)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if switched != step.want {
			t.Fatalf("exit %q: switched %d times, want %d", step.routes.ExitNode, switched, step.want)
		}
	}
}

// Where no browser setting can be made (another proxy is set, or no desktop), programs use the proxy's address: their streams
// through a former exit node end all the same.
func TestStreamsOfAFormerExitNodeEndWithoutABrowserSetting(t *testing.T) {
	lan := exitTestSource{&lanTestSource{routes: lanroute.Routes{Exit: "  return proxy; // exit\n", ExitNode: "personal/a"}}}
	nothing := errors.New("no setting here")
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: &accessTestSource{}, LAN: lan}, PollInterval: 20 * time.Millisecond,
		Configurator: &accessConfiguratorStub{installErr: nothing, refreshErr: nothing}, NoDesktop: func(err error) bool { return errors.Is(err, nothing) }})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer service.Shutdown(context.Background())
	for _, next := range []lanroute.Routes{{Exit: "  return proxy; // exit\n", ExitNode: "personal/b"}, {}} {
		status, conn, reader := connect(t, service.proxy, "news.example.org:443")
		if status != http.StatusOK {
			t.Fatalf("status %d", status)
		}
		lan.mu.Lock()
		lan.routes = next
		lan.mu.Unlock()
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := reader.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("a stream through the former exit node goes on after %q is chosen: %v", next.ExitNode, err)
		}
	}
}
