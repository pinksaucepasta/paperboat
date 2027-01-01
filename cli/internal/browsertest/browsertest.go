// Package browsertest keeps one page open in the installed Chrome for tests of what an open browser does when the system
// proxy changes. The page asks for /tick over and over, downloads /download without end and holds a quiet WebSocket on
// /socket; each starts again when it ends. Every /tick is a new connection, as a new tab's is. The site knows which way
// every one of them came, and how many ticks the page could not load.
package browsertest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The ways a request reaches the site.
const (
	Direct    = "direct"
	Exit      = "exit"
	OtherExit = "other exit"
)

// What the page does.
const (
	Tick     = "tick"
	Download = "download"
	Socket   = "socket"
	Tab      = "tab" // opened by NewSafariTab
)

const page = `<!doctype html><title>open page</title><script>
const sleep = ms => new Promise(done => setTimeout(done, ms));
let failed = 0;
(async () => { for (;;) { try { await (await fetch('/tick?failed=' + failed, {cache: 'no-store'})).text() } catch { failed++ } await sleep(250) } })();
(async () => { for (;;) { try { const r = (await fetch('/download', {cache: 'no-store'})).body.getReader(); while (!(await r.read()).done); } catch {} await sleep(250) } })();
(function open() { const s = new WebSocket(location.protocol.replace('http', 'ws') + '//' + location.host + '/socket'); s.onclose = () => setTimeout(open, 250) })();
</script>`

// Site serves the page on one address per way: what reaches another than the page's own came through an exit.
type Site struct {
	servers map[string]*httptest.Server
	mu      sync.Mutex
	failed  int
	started map[string]int
	open    map[string]int
}

// oneAtATime is taken by the test that has a site: each changes the one system proxy setting, and packages run side by side.
const oneAtATime = "127.0.0.1:17399"

// NewSite serves on ip, an address of this computer that no PAC or browser takes for a local one.
func NewSite(t testing.TB, ip string) *Site { return newSite(t, ip, (*httptest.Server).StartTLS) }

// NewPlainSite is NewSite without TLS, for a browser that cannot be told to take the site's certificate.
func NewPlainSite(t testing.TB, ip string) *Site { return newSite(t, ip, (*httptest.Server).Start) }

func newSite(t testing.TB, ip string, start func(*httptest.Server)) *Site {
	t.Helper()
	turn, err := net.Listen("tcp", oneAtATime)
	for start := time.Now(); err != nil; turn, err = net.Listen("tcp", oneAtATime) {
		if time.Since(start) > 5*time.Minute {
			t.Fatal(err)
		}
		//paperboat:allow-source-policy sleep owner=browsertest reason=bounded-test-pacing
		time.Sleep(time.Second)
	}
	t.Cleanup(func() { _ = turn.Close() })
	s := &Site{servers: map[string]*httptest.Server{}, started: map[string]int{}, open: map[string]int{}}
	listener, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	for _, way := range []string{Direct, Exit, OtherExit} {
		server := httptest.NewUnstartedServer(s.handler(way))
		if s.servers[way] = server; way == Direct {
			_ = server.Listener.Close()
			server.Listener = listener
		}
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		start(server)
		t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	}
	return s
}

// Address is the site's host and port.
func (s *Site) Address() string { return s.servers[Direct].Listener.Addr().String() }

// DialExit is what an exit node (Exit or OtherExit) does for the site.
func (s *Site) DialExit(way string) (net.Conn, error) {
	return net.Dial("tcp", s.servers[way].Listener.Addr().String())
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
		if failed, err := strconv.Atoi(r.URL.Query().Get("failed")); err == nil {
			s.failed = max(s.failed, failed)
		}
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.open[key]--
			s.mu.Unlock()
		}()
		switch r.URL.Path[1:] {
		case Tab:
			_, _ = io.WriteString(w, "a new tab")
		case Tick:
			w.Header().Set("Connection", "close")
		case Download:
			for r.Context().Err() == nil {
				if _, err := w.Write(make([]byte, 1024)); err != nil {
					return
				}
				_ = http.NewResponseController(w).Flush()
				//paperboat:allow-source-policy sleep owner=browsertest reason=bounded-test-pacing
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

// Failed is how many ticks the page could not load so far.
func (s *Site) Failed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// WaitNext waits until what starts on way more often than it had before, and reports how long that took.
func (s *Site) WaitNext(what, way string, before int, within time.Duration) (time.Duration, error) {
	start := time.Now()
	for time.Since(start) < within {
		if s.Started(what, way) > before {
			return time.Since(start), nil
		}
		//paperboat:allow-source-policy sleep owner=browsertest reason=bounded-test-pacing
		time.Sleep(20 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return 0, fmt.Errorf("the open page started no %s over the %s way within %s (started %v, open %v)", what, way, within, s.started, s.open)
}

// Proxy is an HTTP proxy whose every connection goes to the site's side for way. It returns its address.
func (s *Site) Proxy(t testing.TB, way string) string {
	t.Helper()
	forward := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme = "http" }, FlushInterval: -1, Transport: &http.Transport{
		DisableKeepAlives: true, DialContext: func(context.Context, string, string) (net.Conn, error) { return s.DialExit(way) }}}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			forward.ServeHTTP(w, r)
			return
		}
		remote, err := s.DialExit(way)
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

// OpenChrome opens the page in a Chrome of its own, which follows the system proxy, until the test ends. Under
// sudo on macOS it runs as the user who called sudo, in that user's login session: it finds its system services only there.
func (s *Site) OpenChrome(t testing.TB) {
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
	// --no-sandbox: root may run it only then.
	arguments := []string{binary, "--headless=new", "--no-first-run", "--no-default-browser-check", "--ignore-certificate-errors",
		"--disable-component-update", "--disable-gpu", "--no-sandbox", "--use-mock-keychain", "--enable-logging=stderr", "--user-data-dir=" + profile, "https://" + s.Address() + "/"}
	if uid, _ := strconv.Atoi(os.Getenv("SUDO_UID")); runtime.GOOS == "darwin" && os.Geteuid() == 0 && uid != 0 {
		if err := os.Chown(profile, uid, -1); err != nil {
			t.Fatal(err)
		}
		user := strconv.Itoa(uid)
		arguments = append([]string{"/bin/launchctl", "asuser", user, "/usr/bin/sudo", "-n", "-u", "#" + user}, arguments...)
		t.Cleanup(func() { _ = exec.Command("/usr/bin/pkill", "-f", profile).Run() }) // other-os: macOS
	}
	command := exec.Command(arguments[0], arguments[1:]...) // hidden: a headless browser, in tests only
	output, err := os.Create(profile + ".log")
	if err != nil {
		t.Fatal(err)
	}
	command.Stdout, command.Stderr = output, output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
		_ = output.Close()
		if text, _ := os.ReadFile(output.Name()); t.Failed() {
			t.Logf("Chrome said:\n%s", text[:min(len(text), 8<<10)])
		}
		_ = os.Remove(output.Name())
	})
}

// safariName is the site's name for Safari, which never uses a proxy for an address of the Mac itself.
const safariName = "page.example.test"

// OpenSafari opens the page in Safari for the user who called sudo on a CI Mac, until the test ends.
func (s *Site) OpenSafari(t testing.TB) {
	t.Helper()
	const hosts = "/etc/hosts"
	before, err := os.ReadFile(hosts)
	if err != nil {
		t.Fatal(err)
	}
	ip, _, _ := net.SplitHostPort(s.Address())
	t.Cleanup(func() {
		_ = exec.Command("/usr/bin/pkill", "-x", "Safari").Run() // other-os: macOS
		if err := os.WriteFile(hosts, before, 0o644); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(hosts, fmt.Appendf(before[:len(before):len(before)], "\n%s %s\n", ip, safariName), 0o644); err != nil {
		t.Fatal(err)
	}
	s.safari(t, safariName, "/")
}

// NewSafariTab opens another page of the site in the Safari that is open, also by host, which only an exit node reaches.
func (s *Site) NewSafariTab(t testing.TB, host string) {
	if host == "" {
		host = safariName
	}
	s.safari(t, host, "/"+Tab)
}

func (s *Site) safari(t testing.TB, host, path string) {
	t.Helper()
	user := os.Getenv("SUDO_UID")
	_, port, _ := net.SplitHostPort(s.Address())
	command := exec.Command("/bin/launchctl", "asuser", user, "/usr/bin/sudo", "-n", "-u", "#"+user, "/usr/bin/open", "-a", "Safari", "http://"+net.JoinHostPort(host, port)+path) // other-os: macOS
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("open Safari: %v: %s", err, output)
	}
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
