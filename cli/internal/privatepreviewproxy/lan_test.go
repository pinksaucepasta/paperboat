package privatepreviewproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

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

func startLANProxy(t *testing.T, lan LANSource, previews ...AccessRoute) *AccessProxy {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	config := AccessProxyConfig{Source: &accessTestSource{routes: previews}}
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

func TestRenderPACPutsTheExitRuleAfterPreviews(t *testing.T) {
	previews := []AccessRoute{{MatchType: AccessMatchExact, Hostname: "app.preview.example.test"}}
	payload, err := renderPAC("127.0.0.1:9", previews, lanroute.Routes{Exit: "  if (!isPlainHostName(host)) return proxy;\n"})
	if err != nil {
		t.Fatal(err)
	}
	text, at := string(payload), 0
	for _, line := range []string{
		`var proxy = "PROXY 127.0.0.1:9";`,
		`if (host === "app.preview.example.test") return "PROXY 127.0.0.1:9";`,
		`if (!isPlainHostName(host)) return proxy;`,
		`return 'DIRECT';`,
	} {
		next := strings.Index(text[at:], line)
		if next < 0 {
			t.Fatalf("PAC missing or out of order %q:\n%s", line, text)
		}
		at += next + len(line)
	}
	// A rule too large for the PAC never costs the previews theirs, and never lets the rest go direct.
	payload, err = renderPAC("127.0.0.1:9", previews, lanroute.Routes{Exit: strings.Repeat("  // x\n", maximumLANPACBytes)})
	if err != nil || !strings.Contains(string(payload), "app.preview.example.test") || strings.Contains(string(payload), "// x") || !strings.Contains(string(payload), "\n  return proxy;\n") {
		t.Fatalf("%v: %d bytes", err, len(payload))
	}
}

// So many previews that the exit rule no longer fits the PAC give way: the rule sends their names to the proxy too.
func TestRenderPACKeepsTheExitRuleOverPreviews(t *testing.T) {
	previews := make([]AccessRoute, 1000)
	for i := range previews {
		previews[i] = AccessRoute{MatchType: AccessMatchExact, Hostname: fmt.Sprintf("app-%d.preview.example.test", i)}
	}
	for exit, want := range map[string]string{"": "app-999.preview", "  return proxy; // exit\n": "// exit"} {
		payload, err := renderPAC("127.0.0.1:9", previews, lanroute.Routes{Exit: exit})
		if err != nil || !strings.Contains(string(payload), want) || exit != "" && len(payload) > maximumPACBytes || !strings.HasSuffix(string(payload), "return 'DIRECT';\n}\n") {
			t.Fatalf("exit %q: %d bytes, %v", exit, len(payload), err)
		}
	}
}

// Choosing an exit node, or turning it off, takes effect while the preview list cannot be read.
func TestExitChangesWhilePreviewsCannotBeRead(t *testing.T) {
	source := &accessTestSource{routes: []AccessRoute{{MatchType: AccessMatchExact, Hostname: "app.preview.example.test"}}}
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
		if body := readServicePAC(t, url); !strings.Contains(body, "app.preview.example.test") || strings.Contains(body, "// exit") != (exit != "") {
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
	proxy := startLANProxy(t, lan, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.preview.example.test"})
	cases := map[string]int{
		"example.org:443":             http.StatusForbidden,
		"nas.home.example.test:9999":  http.StatusForbidden,
		"tv.home.example.test:81":     http.StatusBadGateway,
		"down.home.example.test:22":   http.StatusServiceUnavailable,
		"app.preview.example.test:80": http.StatusBadRequest, // preview hosts keep their HTTPS-only rule
		"192.168.1.1:0":               http.StatusBadRequest,
		"192.168.1.1:022":             http.StatusBadRequest,
		"[fe80::1%eth0]:22":           http.StatusBadRequest,
		"user@host.example.test:22":   http.StatusBadRequest,
	}
	for authority, want := range cases {
		if status, _, _ := connect(t, proxy, authority); status != want {
			t.Errorf("CONNECT %s: status=%d want %d", authority, status, want)
		}
	}
	for _, opened := range lan.openedHosts() {
		if strings.HasPrefix(opened, "app.preview") || strings.Contains(opened, ":0") {
			t.Fatalf("a refused request reached the LAN table: %s", opened)
		}
	}
	// The preview route itself is unchanged: :443 opens through the preview source, never the LAN table.
	if status, _, _ := connect(t, proxy, "app.preview.example.test:443"); status != http.StatusOK {
		t.Fatalf("preview CONNECT status=%d", status)
	}
	for _, opened := range lan.openedHosts() {
		if strings.HasPrefix(opened, "app.preview") {
			t.Fatalf("preview host went to the LAN table")
		}
	}
}

func TestWithoutLANTheProxyKeepsItsPreviewOnlyRules(t *testing.T) {
	proxy := startLANProxy(t, nil, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.preview.example.test"})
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

func TestAbsoluteURIForAPreviewHostIsRefused(t *testing.T) {
	lan := &lanTestSource{}
	proxy := startLANProxy(t, lan, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.preview.example.test"})
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: proxy.ProxyAddress})}}
	response, err := client.Get("http://app.preview.example.test/")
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
	proxy := startLANProxy(t, lan, AccessRoute{MatchType: AccessMatchExact, Hostname: "app.preview.example.test"})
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
	if text := read(); !strings.Contains(text, "return proxy;") || !strings.Contains(text, "app.preview.example.test") {
		t.Fatalf("PAC during an outage must keep previews and the exit rule (nothing goes direct unseen):\n%s", text)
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

// While the preview routes cannot be read, the proxy cannot tell a preview host from a LAN one: it fails closed.
func TestLANRequestsFailClosedWhilePreviewRoutesAreUnknown(t *testing.T) {
	lan := &lanTestSource{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxy, err := StartAccessProxy(ctx, AccessProxyConfig{Source: &accessTestSource{snapshot: errors.New("signed out")}, LAN: lan})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: proxy.ProxyAddress})}}
	response, err := client.Get("http://app.preview.example.test/")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if status, _, _ := connect(t, proxy, "nas.home.example.test:22"); response.StatusCode != http.StatusServiceUnavailable || status != http.StatusServiceUnavailable || len(lan.openedHosts()) != 0 {
		t.Fatalf("GET status=%d CONNECT status=%d opened=%v", response.StatusCode, status, lan.openedHosts())
	}
}
