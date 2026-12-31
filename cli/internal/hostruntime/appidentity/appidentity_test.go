package appidentity

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

var (
	ada = Visitor{UserID: "usr_1", Email: "ada@example.test", Name: "Ada"}
	bob = Visitor{UserID: "usr_2", Email: "bob@example.test", Name: "Bob"}
)

// connect opens one private connection of who to the app at address and returns the other side's end of it. cancel is a
// revocation.
func connect(t testing.TB, address string, who Visitor) (net.Conn, context.CancelFunc) {
	t.Helper()
	peer, client := tcpPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	open := func(dialCtx context.Context) (net.Conn, error) {
		return Dial(ctx, "tcp", who, func() (net.Conn, error) { return new(net.Dialer).DialContext(dialCtx, "tcp", address) })
	}
	app, err := open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	context.AfterFunc(ctx, func() { _ = client.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Serve(ctx, client, app, open, who)
		_ = client.Close()
		_ = app.Close()
	}()
	t.Cleanup(func() {
		_ = peer.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the connection was still served after both sides ended")
		}
	})
	_ = peer.SetDeadline(time.Now().Add(20 * time.Second))
	return peer, cancel
}

// tcpApp runs serve for each connection to an app and returns its address.
func tcpApp(t testing.TB, serve func(net.Conn)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); serve(conn) }()
		}
	}()
	return listener.Addr().String()
}

// webApp answers each request with the Paperboat headers and trailers it got.
func webApp(t testing.TB) string {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var seen []string
		for _, headers := range []http.Header{r.Header, r.Trailer} {
			for name, values := range headers {
				if strings.Contains(strings.ToLower(name), "paperboat") || name == "X-Sum" {
					seen = append(seen, fmt.Sprintf("%s=%s", name, strings.Join(values, ",")))
				}
			}
		}
		fmt.Fprintf(w, "%s %s host=%s body=%s [%s]", r.Method, r.RequestURI, r.Host, body, strings.Join(seen, " "))
	}))
	server.Config.Protocols = new(http.Protocols)
	server.Config.Protocols.SetHTTP1(true)
	server.Config.Protocols.SetUnencryptedHTTP2(true)
	server.Start()
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}

func answer(t *testing.T, reader *bufio.Reader) (*http.Response, string) {
	t.Helper()
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, string(body)
}

func namesOnly(t *testing.T, body string, who Visitor) {
	t.Helper()
	for _, want := range []string{"Paperboat-User-Id=" + who.UserID, "Paperboat-User-Email=" + who.Email, "Paperboat-User-Name=" + who.Name} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in %s", want, body)
		}
	}
	if strings.Contains(strings.ToLower(body), "mallory") {
		t.Errorf("a forged name reached the app: %s", body)
	}
}

func TestForgedHeadersNeverReachTheApp(t *testing.T) {
	app := webApp(t)
	peer, _ := connect(t, app, ada)
	reader := bufio.NewReader(peer)
	const copies = "Paperboat-User-Email: mallory\r\npaperboat_user_name: mallory\r\nPAPERBOAT-User-Id: mallory\r\nPaperboat.Token.Name: mallory\r\nPaperboat-Visitor-Assertion: mallory\r\n"
	// Every request of a kept connection is checked, not only the first.
	for i := range 3 {
		fmt.Fprintf(peer, "GET /%d?a=1;b=2 HTTP/1.1\r\nHost: app.example.test\r\n%s\r\n", i, copies)
		_, body := answer(t, reader)
		namesOnly(t, body, ada)
		if want := fmt.Sprintf("GET /%d?a=1;b=2 host=app.example.test", i); !strings.HasPrefix(body, want) {
			t.Errorf("request changed: %s", body)
		}
	}
	// Hidden behind Connection, and as trailers.
	fmt.Fprintf(peer, "POST /t HTTP/1.1\r\nHost: a\r\nConnection: Paperboat-User-Email\r\nTransfer-Encoding: chunked\r\nTrailer: X-Sum, Paperboat-User-Email, paperboat_user_name\r\n\r\n5\r\nhello\r\n0\r\nX-Sum: 7\r\nPaperboat-User-Email: mallory\r\npaperboat_user_name: mallory\r\n\r\n")
	_, body := answer(t, reader)
	namesOnly(t, body, ada)
	if !strings.Contains(body, "body=hello") || !strings.Contains(body, "X-Sum=7") {
		t.Errorf("the body or an honest trailer was lost: %s", body)
	}
}

func TestHTTP2RequestsNameTheVisitor(t *testing.T) {
	peer, _ := connect(t, webApp(t), ada)
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: protocols, DialContext: func(context.Context, string, string) (net.Conn, error) { return peer, nil }}
	defer transport.CloseIdleConnections()
	for range 2 {
		request, _ := http.NewRequest("POST", "http://app.example.test/x", strings.NewReader("hello"))
		request.Header.Set("Paperboat-User-Email", "mallory")
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.ProtoMajor != 2 {
			t.Fatalf("answered in %s", response.Proto)
		}
		namesOnly(t, string(body), ada)
	}
}

func TestTwoPeopleOnOneApp(t *testing.T) {
	app := webApp(t)
	first, _ := connect(t, app, ada)
	second, _ := connect(t, app, bob)
	readers := map[net.Conn]*bufio.Reader{first: bufio.NewReader(first), second: bufio.NewReader(second)}
	for range 5 {
		for conn, who := range map[net.Conn]Visitor{first: ada, second: bob} {
			fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: a\r\n\r\n")
			_, body := answer(t, readers[conn])
			namesOnly(t, body, who)
			if other := map[Visitor]string{ada: bob.Email, bob: ada.Email}[who]; strings.Contains(body, other) {
				t.Fatalf("%s got the other person's request: %s", who.Email, body)
			}
		}
	}
}

func TestTokenIsNoPerson(t *testing.T) {
	peer, _ := connect(t, webApp(t), Visitor{Token: "nightly"})
	fmt.Fprint(peer, "GET / HTTP/1.1\r\nHost: a\r\nPaperboat-User-Email: mallory\r\n\r\n")
	_, body := answer(t, bufio.NewReader(peer))
	if !strings.Contains(body, "[Paperboat-Token-Name=nightly]") {
		t.Fatalf("a token's request = %s", body)
	}
}

// A WebSocket's handshake names the visitor, its bytes pass both ways, and a revocation ends it.
func TestWebSocketAndRevocation(t *testing.T) {
	ended := make(chan struct{})
	app := tcpApp(t, func(conn net.Conn) {
		reader := bufio.NewReader(conn)
		request, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		defer close(ended)
		fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: %s\r\nX-Seen: %s\r\n\r\n", request.Header.Get("Upgrade"), request.Header.Values("Paperboat-User-Email"))
		_, _ = io.Copy(conn, reader)
	})
	peer, revoke := connect(t, app, ada)
	fmt.Fprint(peer, "GET /ws HTTP/1.1\r\nHost: a\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nPaperboat-User-Email: mallory\r\n\r\n")
	reader := bufio.NewReader(peer)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 101 || response.Header.Get("X-Seen") != "[ada@example.test]" {
		t.Fatalf("handshake = %d %v", response.StatusCode, response.Header)
	}
	for range 3 {
		fmt.Fprint(peer, "ping")
		echo := make([]byte, 4)
		if _, err := io.ReadFull(reader, echo); err != nil || string(echo) != "ping" {
			t.Fatalf("echo = %q, %v", echo, err)
		}
	}
	revoke()
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("the WebSocket was open after the revocation")
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the app's side stayed open after the revocation")
	}
}

// Bytes that are streamed arrive as they are sent, in both directions.
func TestStreamingIsNotHeldBack(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).EnableFullDuplex()
		buffer := make([]byte, 16)
		for {
			n, err := r.Body.Read(buffer)
			if n > 0 {
				_, _ = w.Write(buffer[:n])
				_ = http.NewResponseController(w).Flush()
			}
			if err != nil {
				return
			}
		}
	}))
	defer server.Close()
	peer, _ := connect(t, server.Listener.Addr().String(), ada)
	reader := bufio.NewReader(peer)
	fmt.Fprint(peer, "POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n3\r\none\r\n")
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 3)
	for _, next := range []string{"one", "two"} {
		if next != "one" {
			fmt.Fprintf(peer, "3\r\n%s\r\n", next)
		}
		if _, err := io.ReadFull(response.Body, got); err != nil || string(got) != next {
			t.Fatalf("streamed %q, %v; want %q", got, err, next)
		}
	}
	fmt.Fprint(peer, "0\r\n\r\n")
	if rest, err := io.ReadAll(response.Body); err != nil || len(rest) != 0 {
		t.Fatalf("end of the stream = %q, %v", rest, err)
	}
}

// Every protocol that is not HTTP passes byte for byte, whoever speaks first, and whois answers for it while it is open.
func TestOtherProtocolsAreUntouched(t *testing.T) {
	for name, sent := range map[string]string{
		"tls": "\x16\x03\x01\x02\x00\x01\x00", "postgres": "\x00\x00\x00\x08\x04\xd2\x16\x2f", "ssh": "SSH-2.0-OpenSSH_9.9\r\n",
		"redis": "*1\r\n$4\r\nPING\r\n", "redis inline": "GET key\r\n", "memcached": "get key\r\n", "no line end": "hello",
		"text like a header": "note\r\nPaperboat-User-Email: x\r\n", "binary": "\xff\x00\x80\n\x00",
		"redis pipeline": "GET key\r\nSET a:b 1\r\nGET c:d\r\n", "syslog": "<34>1 web - - \"GET / HTTP/1.1\" 200\n", "sip": "OPTIONS sip:a SIP/2.0\r\nVia: x\r\n\r\n",
		"rtsp":         "OPTIONS rtsp://a/s RTSP/1.0\r\nCSeq: 1\r\n\r\nSETUP rtsp://a/s/1 RTSP/1.0\r\nCSeq: 2\r\nTransport: RTP/AVP/TCP;interleaved=0-1\r\n\r\n$\x00\x00\x03a:b$\x01\x00\x02\r\n",
		"proxied smtp": "PROXY TCP4 192.0.2.1 192.0.2.2 1 2\r\nEHLO x\r\nMAIL FROM:<a@example.test>\r\n",
		"redis colon":  "GET key\r\nmy:key x\r\n", "text with LF": "hello\nPaperboat-User-Email: x\n",
		"database text": "\x00\x00\x00\x09\x00\x03\x00\x00\x00Q\x00\x00\x00\x20COPY logs FROM STDIN\x00d\x00\x00\x00\x30GET /a FOO\r\nPaperboat-User-Email: x\n",
		"proxy preface": proxyPreface + "\x20\x00\x00\x00\x00\x01", "half a preface": "\r\n\r\nhello\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote := make(chan string, 1)
			app := tcpApp(t, func(conn net.Conn) {
				remote <- conn.RemoteAddr().String()
				_, _ = io.Copy(conn, conn)
			})
			peer, _ := connect(t, app, ada)
			fmt.Fprint(peer, sent)
			got := make([]byte, len(sent))
			if _, err := io.ReadFull(peer, got); err != nil || string(got) != sent {
				t.Fatalf("echo = %q, %v; want %q", got, err, sent)
			}
			address := netip.MustParseAddrPort(<-remote)
			if who, ok := Lookup("tcp", address); !ok || who != ada {
				t.Fatalf("Lookup = %+v, %v", who, ok)
			}
			if _, ok := Lookup("udp", address); ok {
				t.Fatal("a TCP connection was found as UDP")
			}
			_ = peer.(*net.TCPConn).CloseWrite()
			if rest, err := io.ReadAll(peer); err != nil || len(rest) != 0 {
				t.Fatalf("after the half close: %q, %v", rest, err)
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if _, ok := Lookup("tcp", address); !ok {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("Lookup still names a closed connection")
				}
			}
		})
	}
}

func TestAppThatSpeaksFirst(t *testing.T) {
	app := tcpApp(t, func(conn net.Conn) {
		fmt.Fprint(conn, "220 ready\r\n")
		line, _ := bufio.NewReader(conn).ReadString('\n')
		fmt.Fprint(conn, "got "+line)
	})
	peer, _ := connect(t, app, ada)
	reader := bufio.NewReader(peer)
	if line, err := reader.ReadString('\n'); err != nil || line != "220 ready\r\n" {
		t.Fatalf("greeting = %q, %v", line, err)
	}
	fmt.Fprint(peer, "HELO me\r\n")
	if line, err := reader.ReadString('\n'); err != nil || line != "got HELO me\r\n" {
		t.Fatalf("answer = %q, %v", line, err)
	}
}

// An Icecast source sends a request without a length and then audio for as long as it likes.
func TestIcecastSourcesAreStreams(t *testing.T) {
	for name, line := range map[string]string{
		"SOURCE":          "SOURCE /live HTTP/1.0\r\n",
		"PUT, since 2.4":  "PUT /live HTTP/1.1\r\nHost: a\r\nExpect: 100-continue\r\n",
		"SOURCE, version": "SOURCE /live HTTP/1.1\r\nHost: a\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			heard := make(chan string, 2)
			app := tcpApp(t, func(conn net.Conn) {
				reader := bufio.NewReader(conn)
				head := ""
				for !strings.HasSuffix(head, "\r\n\r\n") {
					part, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					head += part
				}
				heard <- head
				fmt.Fprint(conn, "HTTP/1.0 200 OK\r\n\r\n")
				audio := make([]byte, 6)
				_, _ = io.ReadFull(reader, audio)
				heard <- string(audio)
			})
			peer, _ := connect(t, app, ada)
			fmt.Fprint(peer, line+"ice-name: x\r\nPaperboat-User-Email: mallory\r\n\r\n")
			response := make([]byte, len("HTTP/1.0 200 OK\r\n\r\n"))
			if _, err := io.ReadFull(peer, response); err != nil {
				t.Fatalf("no answer before the audio: %v", err)
			}
			fmt.Fprint(peer, "\xff\xfb\x00\n\xff\xfb")
			head := <-heard
			namesOnly(t, strings.ReplaceAll(head, ": ", "="), ada)
			if !strings.HasPrefix(head, line[:strings.Index(line, "\n")]) || !strings.Contains(head, "Ice-Name: x") {
				t.Errorf("head %q", head)
			}
			if audio := <-heard; audio != "\xff\xfb\x00\n\xff\xfb" {
				t.Fatalf("audio %q", audio)
			}
		})
	}
}

// A client may close its sending side and wait for the answer; one that has gone does not hold the app for ever.
func TestClientThatClosesItsSendingSideGetsItsAnswer(t *testing.T) {
	old := halfClosedWait
	halfClosedWait = time.Second
	t.Cleanup(func() { halfClosedWait = old }) // after every connection has ended
	gone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/never" {
			<-r.Context().Done()
			close(gone)
			return
		}
		time.Sleep(300 * time.Millisecond)
		fmt.Fprint(w, "late")
	}))
	defer server.Close()
	ask := func(path string) net.Conn {
		peer, _ := connect(t, server.Listener.Addr().String(), ada)
		fmt.Fprintf(peer, "GET %s HTTP/1.1\r\nHost: a\r\n\r\n", path)
		_ = peer.(*net.TCPConn).CloseWrite()
		return peer
	}
	if all, err := io.ReadAll(ask("/")); err != nil || !strings.HasSuffix(string(all), "late") {
		t.Fatalf("answer %q, %v", all, err)
	}
	ask("/never")
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the app still works for a client that sent nothing more")
	}
}

const forged = "Host: a\r\nPaperboat-User-Email: mallory\r\n\r\n"

// disguised are requests that are not recognised at once: the pieces are sent with a pause between them.
var disguised = map[string][]string{
	"a slow first line":     {"GE", "T / HTTP/1.1\r\n" + forged},
	"a paused method":       {"BREW", " / HTTP/1.1\r\n" + forged},
	"blank lines first":     {"\r\n\r\nGET / HTTP/1.1\r\n" + forged},
	"tabs as separators":    {"GET\t/\tHTTP/1.1\r\n" + forged},
	"a bare CR":             {"GET / HTTP/1.1\r" + forged},
	"lower case version":    {"GET / http/1.1\r\n" + forged},
	"no version":            {"GET /\r\n" + forged},
	"no version, in steps":  {"GET /\r\n", "Paperboat-User", "-Email: mallory\r\n\r\n"},
	"a Latin-1 space":       {"GET\xa0/\xa0HTTP/1.1\r\n" + forged},
	"CR as a separator":     {"GET\r/\rHTTP/1.1\r\n" + forged},
	"odd separators":        {"GET\x0c/\x1cHTTP/1.1\r\n" + forged},
	"words after it":        {"GET / HTTP/1.1 x\r\n" + forged},
	"no such method":        {"G:ET / HTTP/1.1\r\n" + forged},
	"a binary method":       {"\x00\xff / HTTP/1.1\r\n" + forged},
	"a sea of blank lines":  {strings.Repeat("\r\n", 600<<10) + "GET / HTTP/1.1\r\n" + forged},
	"blank lines, paused":   {"\r\n", strings.Repeat("\r\n", 600<<10), "GET / HTTP/1.1\r\n" + forged},
	"kept by an old line":   {"GET /a\r\nConnection: keep-alive\r\n\r\nGET /b HTTP/1.1\r\n" + forged},
	"kept, folded":          {"GET /a\r\n x\r\nFrom me\r\nConnection: keep-alive\r\n\r\nGET /b HTTP/1.1\r\n" + forged},
	"RTSP version":          {"GET / RTSP/1.1\r\n" + forged},
	"RTSP URL":              {"OPTIONS rtsp://x/ RTSP/1.0\r\n" + forged},
	"RTSP star":             {"OPTIONS * RTSP/1.0\r\n" + forged},
	"ICE version":           {"SOURCE / ICE/1.0\r\n" + forged},
	"POST, no version":      {"POST /p\r\n" + forged},
	"star, no version":      {"OPTIONS *\r\n" + forged},
	"bare LF, no version":   {"POST /p\n" + forged},
	"CONNECT, no version":   {"CONNECT a:80\r\n" + forged},
	"any version":           {"GET / FOO\r\n" + forged},
	"LF in the method":      {"a\nGET / HTTP/1.1\r\n" + forged},
	"NUL in the method":     {"\x00\nGET http://a/ X\r\n" + forged},
	"LF in the target":      {"GET \n/ HTTP/1.1\r\n" + forged},
	"LF in a POST":          {"POST a\nb HTTP/1.1\r\n" + forged},
	"LF, any method":        {"FOO a\nb HTTP/1.1\r\n" + forged},
	"LF as a separator":     {"GET\n/ HTTP/1.1\r\n" + forged},
	"two LFs":               {"GET\n\n/ HTTP/1.0\r\n" + forged},
	"POST, any target":      {"POST x\r\n" + forged},
	"any method":            {"FOO x\r\n" + forged},
	"any method, odd":       {"F@O\tx y\r\n" + forged},
	"words of blanks":       {"\xa0 \xa0\r\n" + forged},
	"after an Icecast head": {"SOURCE /x HTTP/1.1\r\nHost: a\r\n\r\nGET / HTTP/1.1\r\n" + forged},
	"in an Icecast head":    {"SOURCE /x HTTP/1.0\r\nX: y\r" + forged},
	"two CRs":               {"a\r\r\nGET / X\r\n" + forged},
	"the method PROXY":      {"PROXY /x y\r\n" + forged},
	"PROXY, any target":     {"PROXY x\r\n" + forged},
	"tab in the method":     {"a\tb /x y\r\n" + forged},
	"a second request":      {"GET /a RTSP/1.1\r\nHost: a\r\n\r\nGET /b HTTP/1.1\r\n" + forged},
	"a second, paused":      {"GET /a RTSP/1.1\r\nHost: a\r\n\r\n", "GET /b HTTP/1.1\r\n" + forged},
	"a folded name":         {"GET / FOO\r\nX: y\r\n Paperboat_User.Email : mallory\r\n\r\n"},
	"a line over 1 MiB":     {"GE", "T /" + strings.Repeat("a", 1<<20) + " HTTP/1.1\r\n" + forged},
	"PROXY version 1":       {"PROXY TCP4 192.0.2.1 192.0.2.2 1 2\r\nGET / HTTP/1.1\r\n" + forged},
	"PROXY version 2":       {proxyPreface + "\x21\x11\x00\x0c123456789012GET / HTTP/1.1\r\n" + forged},
	"PROXY version 2, 0":    {proxyPreface + "\x20\x00\x00\x00GET / HTTP/1.1\r\n" + forged},
}

// A request that is disguised or sent in pieces never reaches the app with a forged name.
func TestDisguisedRequestsAreRefused(t *testing.T) {
	for name, pieces := range disguised {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			seen := make(chan string, 1)
			app := tcpApp(t, func(conn net.Conn) {
				_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
				all, _ := io.ReadAll(conn)
				seen <- string(all)
			})
			peer, _ := connect(t, app, ada)
			for i, piece := range pieces {
				if i > 0 {
					time.Sleep(holdPause + 200*time.Millisecond)
				}
				fmt.Fprint(peer, piece)
			}
			if got := <-seen; strings.Contains(got, "mallory") {
				t.Fatalf("the app got %q", got)
			}
		})
	}
}

// After an upgrade nothing is read any more, so HTTP/2, which would carry further requests, is not offered to the app.
func TestUpgradeToHTTP2IsNotOffered(t *testing.T) {
	seen := make(chan http.Header, 1)
	app := tcpApp(t, func(conn net.Conn) {
		if request, err := http.ReadRequest(bufio.NewReader(conn)); err == nil {
			seen <- request.Header
			fmt.Fprint(conn, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
		}
	})
	peer, _ := connect(t, app, ada)
	fmt.Fprint(peer, "GET / HTTP/1.1\r\nHost: a\r\nConnection: Upgrade, HTTP2-Settings\r\nUpgrade: h2c\r\nHTTP2-Settings: AAMAAABkAAQAAP__\r\n\r\n")
	if response, _ := answer(t, bufio.NewReader(peer)); response.StatusCode != 200 {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if header := <-seen; header.Get("Upgrade") != "" || header.Get("Http2-Settings") != "" {
		t.Fatalf("the app was offered HTTP/2: %v", header)
	}
}

// A request inside a CONNECT tunnel names nobody, forged or real: the app may be no proxy at all.
func TestConnectCarriesNoNames(t *testing.T) {
	inner := make(chan http.Header, 1)
	app := tcpApp(t, func(conn net.Conn) {
		reader := bufio.NewReader(conn)
		if _, err := http.ReadRequest(reader); err != nil {
			return
		}
		fmt.Fprint(conn, "HTTP/1.1 200 OK\r\n\r\n")
		if request, err := http.ReadRequest(reader); err == nil {
			inner <- request.Header
			fmt.Fprint(conn, "HTTP/1.1 204 No Content\r\n\r\n")
		}
	})
	peer, _ := connect(t, app, ada)
	reader := bufio.NewReader(peer)
	fmt.Fprint(peer, "CONNECT db:80 HTTP/1.1\r\nHost: db:80\r\n\r\n")
	if response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect}); err != nil || response.StatusCode != 200 {
		t.Fatalf("CONNECT = %v, %v", response, err)
	}
	fmt.Fprint(peer, "GET / HTTP/1.1\r\nHost: db\r\nPaperboat-User-Email: mallory\r\n\r\n")
	if header := <-inner; header.Get("Paperboat-User-Email") != "" {
		t.Fatalf("inside the tunnel: %v", header)
	}
}

func TestAppThatIsDownGivesNoAnswer(t *testing.T) {
	app := tcpApp(t, func(net.Conn) {}) // accepts and closes
	peer, _ := connect(t, app, ada)
	fmt.Fprint(peer, "GET / HTTP/1.1\r\nHost: a\r\n\r\n")
	if got, _ := io.ReadAll(peer); len(got) != 0 {
		t.Fatalf("an answer nobody gave: %q", got)
	}
}

func TestFromClaims(t *testing.T) {
	token := func(claims string) string {
		return "h." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".s"
	}
	for claims, want := range map[string]Visitor{
		`{"sub":"usr_1","email":"ada@example.test","name":"Ada"}`: ada,
		`{"sub":"usr_1","token_name":"nightly"}`:                  {Token: "nightly"},
		`not json`:                                                {},
	} {
		if got := FromClaims(token(claims)); got != want {
			t.Errorf("FromClaims(%s) = %+v", claims, got)
		}
	}
	if FromClaims("credential") != (Visitor{}) {
		t.Error("a string that is no token named somebody")
	}
	header := http.Header{}
	Visitor{UserID: "usr_1", Name: "Zoë\r\nX: y"}.Set(header)
	if got := header.Get("Paperboat-User-Name"); strings.ContainsAny(got, "\r\në") || !strings.HasPrefix(got, "=?utf-8?q?") {
		t.Errorf("name header = %q", got)
	}
}

// Two connections can come from one address when they go to different apps; each must have an address of its own.
func TestDialNeverSharesAnAddress(t *testing.T) {
	first, second := tcpApp(t, func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) }), tcpApp(t, func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) })
	one, err := Dial(t.Context(), "tcp", ada, func() (net.Conn, error) { return net.Dial("tcp", first) })
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	taken := &sameAddress{address: one.LocalAddr()}
	dials := 0
	two, err := Dial(t.Context(), "tcp", bob, func() (net.Conn, error) {
		conn, err := net.Dial("tcp", second)
		if dials++; dials == 1 && err == nil {
			taken.Conn = conn
			return taken, nil
		}
		return conn, err
	})
	if err != nil {
		t.Fatal(err)
	}
	defer two.Close()
	if who, _ := Lookup("tcp", netip.MustParseAddrPort(one.LocalAddr().String())); who != ada || dials != 2 {
		t.Fatalf("the first connection is %+v after %d dials", who, dials)
	}
	if _, err := taken.Conn.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("the connection with the taken address was kept: %v", err)
	}
}

type sameAddress struct {
	net.Conn
	address net.Addr
}

func (c *sameAddress) LocalAddr() net.Addr { return c.address }

// BenchmarkTransfer compares a big download through Serve with a plain copy (Join), as it was before. The peer's side is
// encrypted, as a private connection is.
func BenchmarkTransfer(b *testing.B) {
	const size = 256 << 20
	block := make([]byte, 64<<10)
	send := func(w io.Writer) {
		for sent := 0; sent < size; sent += len(block) {
			if _, err := w.Write(block); err != nil {
				return
			}
		}
	}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(size))
		send(w)
	}))
	defer web.Close()
	secure := httptest.NewTLSServer(nil) // for its certificate
	defer secure.Close()
	raw := tcpApp(b, func(conn net.Conn) { _, _ = conn.Read(make([]byte, 1)); send(conn) })
	for _, test := range []struct {
		name, address, request string
		serve                  bool
	}{
		{"http/plain-copy", web.Listener.Addr().String(), "GET / HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n", false},
		{"http/serve", web.Listener.Addr().String(), "GET / HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n", true},
		{"tcp/plain-copy", raw, "\x00", false},
		{"tcp/serve", raw, "\x00", true},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.SetBytes(size)
			for b.Loop() {
				peer, client := tcpPair(b)
				peer, client = tls.Client(peer, &tls.Config{InsecureSkipVerify: true}), tls.Server(client, secure.TLS)
				app, err := net.Dial("tcp", test.address)
				if err != nil {
					b.Fatal(err)
				}
				go func() {
					if test.serve {
						_ = Serve(context.Background(), client, app, func(context.Context) (net.Conn, error) { return net.Dial("tcp", test.address) }, ada)
					} else {
						_ = Join(client, app)
					}
					_ = client.Close()
					_ = app.Close()
				}()
				fmt.Fprint(peer, test.request)
				if n, err := io.Copy(io.Discard, peer); err != nil || n < size {
					b.Fatalf("got %d bytes, %v", n, err)
				}
				_ = peer.Close()
			}
		})
	}
}

func tcpPair(t testing.TB) (peer, client net.Conn) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if peer, err = net.Dial("tcp", listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if client, err = listener.Accept(); err != nil {
		t.Fatal(err)
	}
	return peer, client
}

// A binary protocol whose first bytes could begin a word is not held for the rest of a line.
func TestBinaryProtocolsAreNotHeld(t *testing.T) {
	peer, _ := connect(t, tcpApp(t, func(conn net.Conn) { _, _ = io.Copy(conn, conn) }), ada)
	start := time.Now()
	fmt.Fprint(peer, "0\x0c\x02\x01\x01`\x07") // an LDAP bind
	if _, err := io.ReadFull(peer, make([]byte, 7)); err != nil || time.Since(start) >= holdPause {
		t.Fatalf("answered after %v, %v", time.Since(start), err)
	}
}

// BenchmarkGuard reads uploads of other protocols through the guard.
func BenchmarkGuard(b *testing.B) {
	random := make([]byte, 1<<20)
	_, _ = rand.Read(random)
	for name, block := range map[string][]byte{
		"zeros": make([]byte, 1<<20), "encrypted": random, "rtsp": append([]byte("OPTIONS rtsp://a/ RTSP/1.0\r\n\r\n"), random...),
	} {
		b.Run(name, func(b *testing.B) {
			const blocks = 64
			b.SetBytes(int64(blocks * len(block)))
			for b.Loop() {
				readers := make([]io.Reader, blocks)
				for i := range readers {
					readers[i] = bytes.NewReader(block)
				}
				if _, err := io.CopyBuffer(struct{ io.Writer }{io.Discard}, struct{ io.Reader }{newGuard(io.MultiReader(readers...))}, make([]byte, 32<<10)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// A request line with raw UTF-8 in its path is still a request.
func TestRawUTF8PathIsARequest(t *testing.T) {
	if got := firstLine([]byte("GET /caf\xc3\xa9 HTTP/1.1\r\n")); got != httpLine {
		t.Fatalf("firstLine = %v", got)
	}
}
