// Package browsertest keeps one page open in the installed Chrome for tests of what an open browser does when the system
// proxy changes. The page asks for /tick over and over, downloads /download without end and holds a quiet WebSocket on
// /socket; each starts again when it ends. The site knows which way every one of them came.
package browsertest

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The ways a request reaches the site.
const (
	Direct = "direct"
	Exit   = "exit"
)

// What the page does.
const (
	Tick     = "tick"
	Download = "download"
	Socket   = "socket"
)

const page = `<!doctype html><title>open page</title><script>
const sleep = ms => new Promise(done => setTimeout(done, ms));
(async () => { for (;;) { try { await (await fetch('/tick', {cache: 'no-store'})).text() } catch {} await sleep(250) } })();
(async () => { for (;;) { try { const r = (await fetch('/download', {cache: 'no-store'})).body.getReader(); while (!(await r.read()).done); } catch {} await sleep(250) } })();
(function open() { const s = new WebSocket('wss://' + location.host + '/socket'); s.onclose = () => setTimeout(open, 250) })();
</script>`

// Site serves the page on two addresses: what reaches the second one came through an exit.
type Site struct {
	direct, exit *httptest.Server
	mu           sync.Mutex
	started      map[string]int
	open         map[string]int
}

// NewSite serves on ip, an address of this computer that no PAC or browser takes for a local one.
func NewSite(t testing.TB, ip string) *Site {
	t.Helper()
	s := &Site{started: map[string]int{}, open: map[string]int{}}
	listener, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	s.direct, s.exit = httptest.NewUnstartedServer(s.handler(Direct)), httptest.NewUnstartedServer(s.handler(Exit))
	_ = s.direct.Listener.Close()
	s.direct.Listener = listener
	for _, server := range []*httptest.Server{s.direct, s.exit} {
		server.EnableHTTP2 = true
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.StartTLS()
		t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	}
	return s
}

// Address is the site's host and port.
func (s *Site) Address() string { return s.direct.Listener.Addr().String() }

// DialExit is what an exit node does for the site.
func (s *Site) DialExit() (net.Conn, error) {
	return net.Dial("tcp", s.exit.Listener.Addr().String())
}

func (s *Site) handler(way string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, page)
			return
		}
		key := r.URL.Path[1:] + " " + way
		s.mu.Lock()
		s.started[key]++
		s.open[key]++
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.open[key]--
			s.mu.Unlock()
		}()
		switch r.URL.Path[1:] {
		case Download:
			for r.Context().Err() == nil {
				if _, err := w.Write(make([]byte, 1024)); err != nil {
					return
				}
				_ = http.NewResponseController(w).Flush()
				time.Sleep(50 * time.Millisecond)
			}
		case Socket:
			if conn, err := websocket.Accept(w, r, nil); err == nil {
				_, _, _ = conn.Read(r.Context())
				_ = conn.CloseNow()
			}
		}
	})
}

// Started counts what began on way so far.
func (s *Site) Started(what, way string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started[what+" "+way]
}

// Open counts what is going on over way now.
func (s *Site) Open(what, way string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open[what+" "+way]
}

// WaitNext waits until what starts on way more often than it had before, and reports how long that took.
func (s *Site) WaitNext(what, way string, before int, within time.Duration) (time.Duration, error) {
	start := time.Now()
	for time.Since(start) < within {
		if s.Started(what, way) > before {
			return time.Since(start), nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return 0, fmt.Errorf("the open page started no %s over the %s way within %s (started %v, open %v)", what, way, within, s.started, s.open)
}

// Proxy is an HTTP proxy whose every connection goes to the site's exit side. It returns its address.
func (s *Site) Proxy(t testing.TB) string {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		remote, err := s.DialExit()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer remote.Close()
		local, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer local.Close()
		_, _ = io.WriteString(local, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { _, _ = io.Copy(remote, local); _ = remote.Close() }()
		_, _ = io.Copy(local, remote)
	}))
	t.Cleanup(func() { proxy.CloseClientConnections(); proxy.Close() })
	return proxy.Listener.Addr().String()
}

// OpenChrome opens the page in a Chrome of its own, which follows the system proxy, until the test ends. prepare changes
// the command before it starts (the user, the environment); profile is its directory.
func (s *Site) OpenChrome(t testing.TB, prepare func(command *exec.Cmd, profile string) error) {
	t.Helper()
	binary, err := chrome()
	if err != nil {
		if os.Getenv("CI") == "" {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	profile, err := os.MkdirTemp("", "pb-open-browser-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(profile) }) // best effort: Chrome's helpers may still be going
	command := exec.Command(binary, "--headless=new", "--no-first-run", "--no-default-browser-check", "--ignore-certificate-errors",
		"--disable-component-update", "--disable-gpu", "--user-data-dir="+profile, "https://"+s.Address()+"/")
	if prepare != nil {
		if err := prepare(command, profile); err != nil {
			t.Fatal(err)
		}
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
}

func chrome() (string, error) {
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	case "windows":
		for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
			candidates = append(candidates, filepath.Join(root, `Google\Chrome\Application\chrome.exe`))
		}
	default:
		candidates = []string{"google-chrome", "chromium", "chromium-browser"}
	}
	for _, candidate := range candidates {
		if path, err := exec.LookPath(candidate); err == nil {
			return path, nil
		}
	}
	return "", errors.New("no Chrome is installed")
}
