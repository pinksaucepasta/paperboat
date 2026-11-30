package httpaccess

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"
)

// What the wrapper must not change about the writer: a streamed chunk leaves when the handler flushes it, a hijacked
// connection carries bytes both ways, a protocol upgrade passes a reverse proxy, sendfile and the response controller
// reach the server's own writer. Each runs with and without Report, which also changes the request the handler sees.

func bothModes(t *testing.T, run func(t *testing.T, options Options, log *lines)) {
	for _, mode := range []string{"plain", "reporting"} {
		t.Run(mode, func(t *testing.T) {
			log := &lines{}
			var reports *[]Failure
			if mode == "reporting" {
				reports = &[]Failure{}
			}
			run(t, testOptions(log, reports), log)
		})
	}
}

// endLine waits for the one end line: a handler returns after its client has the answer.
func endLine(t *testing.T, log *lines) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if all := log.all(t); len(all) == 1 {
			return all[0]
		} else if len(all) > 1 || time.Now().After(deadline) {
			t.Fatalf("end lines: %v", all)
		}
	}
}

func TestFlushReachesTheClientWhileTheHandlerRuns(t *testing.T) {
	flushes := map[string]func(http.ResponseWriter) error{
		"Flusher":            func(w http.ResponseWriter) error { w.(http.Flusher).Flush(); return nil },
		"ResponseController": func(w http.ResponseWriter) error { return http.NewResponseController(w).Flush() },
	}
	for _, protocol := range []int{1, 2} {
		for name, flush := range flushes {
			t.Run(map[int]string{1: "HTTP1/", 2: "HTTP2/"}[protocol]+name, func(t *testing.T) {
				bothModes(t, func(t *testing.T, options Options, log *lines) {
					release := make(chan struct{})
					server := httptest.NewUnstartedServer(Wrap(options, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						for _, chunk := range []string{"first\n", "second\n"} {
							_, _ = io.WriteString(w, chunk)
							if err := flush(w); err != nil {
								t.Error(err)
							}
							// The next chunk waits for the client to have read this one.
							select {
							case <-release:
							case <-time.After(10 * time.Second):
								t.Error("the client never read " + strings.TrimSpace(chunk))
								return
							}
						}
					})))
					server.EnableHTTP2 = protocol == 2
					if protocol == 2 {
						server.StartTLS()
					} else {
						server.Start()
					}
					defer server.Close()
					response, err := server.Client().Get(server.URL)
					if err != nil {
						t.Fatal(err)
					}
					defer response.Body.Close()
					if response.ProtoMajor != protocol {
						t.Fatalf("protocol %s", response.Proto)
					}
					body := bufio.NewReader(response.Body)
					for _, want := range []string{"first\n", "second\n"} {
						if got, err := body.ReadString('\n'); err != nil || got != want {
							t.Fatalf("read %q, %v; want %q", got, err, want)
						}
						release <- struct{}{}
					}
					if _, err := io.Copy(io.Discard, body); err != nil {
						t.Fatal(err)
					}
					if line := endLine(t, log); line["status"] != float64(200) {
						t.Fatalf("line %v", line)
					}
				})
			})
		}
	}
}

// dialUpgrade sends an upgrade request and returns the connection past the 101 answer.
func dialUpgrade(t *testing.T, address string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: "+address+"\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil || response.StatusCode != http.StatusSwitchingProtocols || response.Header.Get("Upgrade") != "echo" {
		t.Fatalf("upgrade answer %v, %v", response, err)
	}
	return conn, reader
}

// echo answers the upgrade on the hijacked connection and returns every line it receives until the peer closes.
func echo(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: echo\r\n\r\n")
		for buffered.Flush() == nil {
			line, err := buffered.ReadString('\n')
			if err != nil {
				return
			}
			_, _ = buffered.WriteString(line)
		}
	}
}

func exchange(t *testing.T, conn net.Conn, reader *bufio.Reader) {
	t.Helper()
	for _, want := range []string{"one\n", "two\n", strings.Repeat("x", 64<<10) + "\n"} {
		go func() { _, _ = io.WriteString(conn, want) }()
		if got, err := reader.ReadString('\n'); err != nil || got != want {
			t.Fatalf("echo of %d bytes: %d bytes, %v", len(want), len(got), err)
		}
	}
}

func TestHijackedConnectionCarriesBytesBothWays(t *testing.T) {
	bothModes(t, func(t *testing.T, options Options, log *lines) {
		server := httptest.NewServer(Wrap(options, echo(t)))
		defer server.Close()
		conn, reader := dialUpgrade(t, server.Listener.Addr().String())
		exchange(t, conn, reader)
		_ = conn.Close()
		if line := endLine(t, log); line["status"] != float64(101) || line["level"] != "INFO" {
			t.Fatalf("line %v", line)
		}
	})
}

// The edge's WebSocket path: httputil.ReverseProxy hijacks the wrapped writer through http.ResponseController.
func TestProtocolUpgradePassesAReverseProxy(t *testing.T) {
	bothModes(t, func(t *testing.T, options Options, log *lines) {
		backend := httptest.NewServer(echo(t))
		defer backend.Close()
		target, err := url.Parse(backend.URL)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
			t.Error(err)
			w.WriteHeader(http.StatusBadGateway)
		}
		front := httptest.NewServer(Wrap(options, proxy))
		defer front.Close()
		conn, reader := dialUpgrade(t, front.Listener.Addr().String())
		exchange(t, conn, reader)
		_ = conn.Close()
		if line := endLine(t, log); line["status"] != float64(101) {
			t.Fatalf("line %v", line)
		}
	})
}

type sendfileWriter struct {
	*httptest.ResponseRecorder
	reads int
}

func (w *sendfileWriter) ReadFrom(source io.Reader) (int64, error) {
	w.reads++
	return io.Copy(struct{ io.Writer }{w.ResponseRecorder}, source)
}

func (w *sendfileWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, http.ErrNotSupported
}

func TestCopyUsesTheServersReadFrom(t *testing.T) {
	bothModes(t, func(t *testing.T, options Options, log *lines) {
		destination := &sendfileWriter{ResponseRecorder: httptest.NewRecorder()}
		Wrap(options, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// A source without WriteTo, as a file is: io.Copy then asks the destination.
			if _, err := io.Copy(w, struct{ io.Reader }{strings.NewReader("file body")}); err != nil {
				t.Error(err)
			}
			// A hijack the server refuses leaves the answer what it was.
			if _, _, err := w.(http.Hijacker).Hijack(); err == nil {
				t.Error("hijack succeeded")
			}
		})).ServeHTTP(destination, httptest.NewRequest(http.MethodGet, "/", nil))
		if destination.reads != 1 || destination.Body.String() != "file body" {
			t.Fatalf("ReadFrom calls %d, body %q", destination.reads, destination.Body.String())
		}
		if line := endLine(t, log); line["status"] != float64(200) {
			t.Fatalf("line %v", line)
		}
	})
}

func TestResponseControllerReachesTheServersWriter(t *testing.T) {
	bothModes(t, func(t *testing.T, options Options, _ *lines) {
		server := httptest.NewServer(Wrap(options, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			controller := http.NewResponseController(w)
			for name, err := range map[string]error{
				"EnableFullDuplex": controller.EnableFullDuplex(),
				"SetReadDeadline":  controller.SetReadDeadline(time.Now().Add(time.Minute)),
				"SetWriteDeadline": controller.SetWriteDeadline(time.Now().Add(time.Minute)),
			} {
				if err != nil {
					t.Error(name, err)
				}
			}
			// Full duplex: each request line is answered while the body is still open.
			body := bufio.NewReader(r.Body)
			for {
				line, err := body.ReadString('\n')
				if err != nil {
					return
				}
				_, _ = io.WriteString(w, line)
				if err := controller.Flush(); err != nil {
					t.Error(err)
				}
			}
		})))
		defer server.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		requestBody, send := io.Pipe()
		defer send.Close()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, requestBody)
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = io.WriteString(send, "ping\n") }()
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		answers := bufio.NewReader(response.Body)
		for index, want := range []string{"ping\n", "pong\n"} {
			if index > 0 {
				if _, err := io.WriteString(send, want); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := answers.ReadString('\n'); err != nil || got != want {
				t.Fatalf("read %q, %v; want %q", got, err, want)
			}
		}
	})
}
