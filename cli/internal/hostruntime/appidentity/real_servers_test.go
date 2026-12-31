package appidentity

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Real servers read more as a request than the standard allows. Each prints the port it took, then answers every request
// with the user it was told.
const (
	pythonServers = `
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer
from socketserver import ThreadingMixIn
from wsgiref.simple_server import WSGIRequestHandler, WSGIServer
class Threads(ThreadingMixIn):
    daemon_threads = True
    request_queue_size = 128 # Windows refuses the connections over it, and the usual is 5
class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def do_GET(self):
        body = ("user=%s;" % self.headers.get("Paperboat-User-Email")).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def __getattr__(self, name):
        if name.startswith("do_"):
            return self.do_GET
        raise AttributeError(name)
    def log_message(self, *args): pass
class Quiet(WSGIRequestHandler):
    def log_message(self, *args): pass
def app(environ, start):
    start("200 OK", [("Content-Type", "text/plain")])
    return [("user=%s;" % environ.get("HTTP_PAPERBOAT_USER_EMAIL")).encode()]
if sys.argv[1] == "gunicorn":
    from gunicorn.app.base import BaseApplication
    class Gunicorn(BaseApplication):
        def load_config(self):
            for name, value in {
                "bind": "127.0.0.1:0", "worker_class": "gthread", "threads": 64, "timeout": 4,
                "when_ready": lambda server: print(server.LISTENERS[0].sock.getsockname()[1], flush=True),
            }.items():
                self.cfg.set(name, value)
        def load(self): return app
    Gunicorn().run()
if sys.argv[1] == "waitress":
    import waitress
    server = waitress.create_server(app, host="127.0.0.1", port=0, threads=64)
    print(server.effective_port, flush=True)
    server.run()
if sys.argv[1] == "wsgiref":
    class Server(Threads, WSGIServer): pass
    server = Server(("127.0.0.1", 0), Quiet)
    server.set_app(app)
else:
    class Server(Threads, HTTPServer): pass
    server = Server(("127.0.0.1", 0), Handler)
print(server.server_address[1], flush=True)
server.serve_forever()
`
	nodeServer = `
const server = require("http").createServer((q, r) => r.end("user=" + q.headers["paperboat-user-email"] + ";"));
server.listen(0, "127.0.0.1", () => console.log(server.address().port));
`
)

// startServer runs a program that prints the port it listens on, and returns its address.
func startServer(t *testing.T, program string, args ...string) string {
	t.Helper()
	command := exec.Command(program, args...)
	var log bytes.Buffer
	command.Stderr = &log
	command.WaitDelay = time.Second // gunicorn's worker outlives it for a moment
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	port, err := bufio.NewReader(output).ReadString('\n')
	if err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		t.Fatalf("%s did not start: %v\n%s", program, err, log.String())
	}
	return net.JoinHostPort("127.0.0.1", strings.TrimSpace(port))
}

func TestRealPythonServersGetNoForgedNames(t *testing.T) {
	python := ""
	for _, name := range []string{"python3", "python"} {
		if path, err := exec.LookPath(name); err == nil && exec.Command(path, "-c", "import wsgiref").Run() == nil {
			python = path
			break
		}
	}
	if python == "" {
		t.Skip("no Python on this machine")
	}
	script := filepath.Join(t.TempDir(), "servers.py")
	if err := os.WriteFile(script, []byte(pythonServers), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("wsgiref", func(t *testing.T) {
		checkRealServer(t, startServer(t, python, script, "wsgiref"), "no such method", "CR as a separator")
	})
	t.Run("http.server", func(t *testing.T) {
		// "kept by an old line" fools Python 3.12.3 too, but not the newer Python of CI, so it is not asked for here.
		checkRealServer(t, startServer(t, python, script, "http.server"), "no such method")
	})
	// These two are installed by tools/ci-job.sh (cli, real servers step).
	for name, fooled := range map[string][]string{"gunicorn": {"LF in the target"}, "waitress": {"POST, any target", "any method", "any method, odd"}} {
		t.Run(name, func(t *testing.T) {
			if exec.Command(python, "-c", "import "+name+", "+name+map[string]string{"gunicorn": ".app.base"}[name]).Run() != nil {
				t.Skip("no " + name + " on this machine")
			}
			checkRealServer(t, startServer(t, python, script, name), fooled...)
		})
	}
}

func TestRealNodeServerGetsNoForgedNames(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no Node.js on this machine")
	}
	checkRealServer(t, startServer(t, node, "-e", nodeServer), "a sea of blank lines", "POST, no version", "RTSP version")
}

func TestRealGoServerGetsNoForgedNames(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "user=%s;", r.Header.Get("Paperboat-User-Email"))
	}))
	defer server.Close()
	checkRealServer(t, server.Listener.Addr().String(), "a line over 1 MiB")
}

// checkRealServer sends every disguised request to a real server through Serve. fooled names some that this server takes
// when they reach it directly, which shows that the check can fail.
func checkRealServer(t *testing.T, address string, fooled ...string) {
	direct, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	_ = direct.Close()
	send := func(t *testing.T, conn net.Conn, pieces []string) string {
		go func() { // the server may answer before it has read everything
			for i, piece := range pieces {
				if i > 0 {
					time.Sleep(holdPause + 200*time.Millisecond)
				}
				if _, err := io.WriteString(conn, piece); err != nil {
					return
				}
			}
		}()
		_ = conn.SetReadDeadline(time.Now().Add(time.Duration(len(pieces))*(holdPause+200*time.Millisecond) + 2*time.Second))
		answer, _ := io.ReadAll(conn)
		return string(answer)
	}
	for _, name := range fooled {
		conn, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		if got := send(t, conn, disguised[name]); !strings.Contains(got, "user=mallory;") {
			t.Errorf("%s: sent directly, the server answered %q; the check proves nothing", name, got)
		}
		_ = conn.Close()
	}
	peer, _ := connect(t, address, ada)
	fmt.Fprint(peer, "GET / HTTP/1.1\r\nConnection: close\r\n"+forged)
	if got, _ := io.ReadAll(peer); !strings.Contains(string(got), "user="+ada.Email+";") || strings.Contains(string(got), "mallory") {
		t.Errorf("a plain request: %q", got)
	}
	t.Run("disguised", func(t *testing.T) {
		for name, pieces := range disguised {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				peer, _ := connect(t, address, ada)
				if got := send(t, peer, pieces); strings.Contains(got, "mallory") {
					t.Fatalf("the server was told %q", got)
				}
			})
		}
	})
}
