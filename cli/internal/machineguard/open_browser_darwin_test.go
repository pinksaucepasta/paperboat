//go:build darwin

package machineguard

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/browsertest"
)

// openBrowserIP is an address for documentation (RFC 5737): no PAC rule and no browser takes it for a local one.
const openBrowserIP = "203.0.113.7"

// The real system setting and a browser that has been open for a while: its page goes through the exit node soon after that
// is turned on, through another one once that is chosen, and directly after it is turned off; so does a new tab.
func TestOpenBrowserFollowsTheExitNode(t *testing.T) {
	t.Run("Chrome", func(t *testing.T) { followsTheExitNode(t, browsertest.NewSite, (*browsertest.Site).OpenChrome, nil) })
	t.Run("Safari", func(t *testing.T) {
		followsTheExitNode(t, browsertest.NewPlainSite, (*browsertest.Site).OpenSafari, (*browsertest.Site).NewSafariTab)
	})
}

func followsTheExitNode(t *testing.T, newSite func(testing.TB, string) *browsertest.Site, open func(*browsertest.Site, testing.TB), newTab func(*browsertest.Site, testing.TB, string)) {
	uid, _ := strconv.Atoi(os.Getenv("SUDO_UID"))
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Geteuid() != 0 || uid == 0 {
		t.Skip("setting the proxy needs root on a CI machine")
	}
	if out, err := exec.Command("/sbin/ifconfig", "lo0", "alias", openBrowserIP, "netmask", "255.255.255.255").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("/sbin/ifconfig", "lo0", "-alias", openBrowserIP).Run() })
	site := newSite(t, openBrowserIP)
	real := ofThisComputer // the site is; Safari may use the guard's proxy a while longer after the exit node is off
	ofThisComputer = func(netip.Addr) bool { return false }
	t.Cleanup(func() { ofThisComputer = real })
	on, other := exitPAC(site.Proxy(t, browsertest.Exit)), exitPAC(site.Proxy(t, browsertest.OtherExit))

	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	conn := &pacConn{}
	g := &guardServer{cfg: Config{StateDir: state}, connections: map[controlConn]string{conn: strconv.Itoa(uid)}}
	stop := g.startLeasePAC(t.Context())
	t.Cleanup(func() {
		stop()
		if err := removeLeaseProxy(context.Background(), state); err != nil {
			t.Error(err)
		}
	})
	register := func(body string) {
		t.Helper()
		g.mu.Lock()
		defer g.mu.Unlock()
		if body == on {
			if err := g.armSwitch(strconv.Itoa(uid), nil); err != nil {
				t.Fatal(err)
			}
		}
		if err := g.setLeasePAC(conn, body); err != nil {
			t.Fatal(err)
		}
	}
	open(site, t)
	if _, err := site.WaitNext(browsertest.Tick, browsertest.Direct, 3, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Second) // past Chromium's first look at a PAC it knows (8 s); the next is 32 s later
	for _, step := range []struct{ name, body, way, left string }{
		{"on", on, browsertest.Exit, browsertest.Direct},
		{"another", other, browsertest.OtherExit, browsertest.Exit},
		{"off", "", browsertest.Direct, browsertest.OtherExit},
		{"on again", on, browsertest.Exit, browsertest.Direct},
	} {
		downloads, sockets := site.Started(browsertest.Download, step.way), site.Started(browsertest.Socket, step.way)
		register(step.body)
		took, err := site.WaitNext(browsertest.Tick, step.way, site.Started(browsertest.Tick, step.way), 15*time.Second)
		if err != nil {
			t.Fatalf("exit node %s: %v", step.name, err)
		}
		t.Logf("exit node %s: the open page's next request went the new way after %s", step.name, took.Round(10*time.Millisecond))
		time.Sleep(500 * time.Millisecond) // one that was under way
		before := site.Started(browsertest.Tick, step.left)
		time.Sleep(2 * time.Second)
		if late := site.Started(browsertest.Tick, step.left) - before; late != 0 {
			t.Fatalf("exit node %s: %d requests still went the %s way", step.name, late, step.left)
		}
		if newTab != nil {
			hosts := []string{"", "203.0.113.201"} // the site's name, and an address that is nowhere but behind the exit node
			if step.way == browsertest.Direct {
				hosts = hosts[:1]
			}
			for _, host := range hosts {
				tabs := site.Started(browsertest.Tab, step.way)
				newTab(site, t, host)
				if _, err := site.WaitNext(browsertest.Tab, step.way, tabs, 15*time.Second); err != nil {
					t.Fatalf("exit node %s: a new tab, %s: %v", step.name, host, err)
				}
			}
		}
		if err := leaseProxyLeftover(state); (err != nil) != (step.body != "") {
			t.Fatalf("exit node %s: the system setting from before: %v", step.name, err)
		}
		if step.name != "on" {
			continue // from here on they run through the exit node, whose streams hostd ends; there is none here
		}
		for what, before := range map[string]int{browsertest.Download: downloads, browsertest.Socket: sockets} {
			if _, err := site.WaitNext(what, step.way, before, 15*time.Second); err != nil { // the page starts it once the former has ended
				t.Fatalf("exit node %s: what was open still runs directly: %v", step.name, err)
			}
		}
	}
}

// exitPAC is hostd's PAC with an exit node that takes every host.
func exitPAC(proxy string) string {
	return "function FindProxyForURL(url, host) {\n" +
		"  host = host.toLowerCase().replace(/\\.$/, '').replace(/^\\[|\\]$/g, '');\n" +
		"  var proxy = \"PROXY " + proxy + "\";\n  return proxy;\n  return 'DIRECT';\n}\n"
}

// The guard's proxy gives a program's connection to the proxy of its user; a user without a PAC goes directly, to this
// computer's own services as themselves, and one whose daemon is away nowhere.
func TestSystemProxyKeepsUsersApart(t *testing.T) {
	uid := os.Getenv("SUDO_UID")
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Geteuid() != 0 || uid == "" {
		t.Skip("connects as two users: root on a CI machine")
	}
	site := func(name string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect {
				_, _ = io.WriteString(w, name)
				return
			}
			conn, buffered, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
			_, _ = http.ReadRequest(buffered.Reader)
			_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(name), name)
		}))
		t.Cleanup(server.Close)
		return server.Listener.Addr().String()
	}
	direct, proxy := site("direct"), site("proxy")
	state := t.TempDir()
	conn := &pacConn{}
	g := &guardServer{cfg: Config{StateDir: state}, connections: map[controlConn]string{conn: uid}}
	stop, err := g.startSystemProxy()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	get := func(user, way string) string {
		out, _ := exec.Command("/usr/bin/sudo", "-n", "-u", "#"+user, "/usr/bin/curl", way, "-m", "10", "--noproxy", "", "-x", "http://"+systemProxyAddress, "http://"+direct+"/").Output()
		return string(out)
	}
	set := func(body string) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if err := g.setLeasePAC(conn, body); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, user, want string) {
		t.Helper()
		for _, way := range []string{"-sf", "-sfp"} { // a plain request, and CONNECT
			if got := get(user, way); got != want {
				t.Fatalf("%s, user %s, curl %s: %q, want %q", when, user, way, got, want)
			}
		}
	}
	// A service of this computer is reached, and sees the user, not root.
	own := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tuple, err := clientTuple(r.Context().Value(leaseConnKey{}).(net.Conn))
		if err != nil {
			t.Error(err)
			return
		}
		seen, err := attributeOwner(tuple, platformLookupOwners)
		_, _ = fmt.Fprint(w, seen, err)
	}))
	own.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, leaseConnKey{}, c)
	}
	own.Start()
	t.Cleanup(own.Close)
	for _, user := range []string{uid, "0"} {
		for _, way := range []string{"-sf", "-sfp"} {
			out, err := exec.Command("/usr/bin/sudo", "-n", "-u", "#"+user, "/usr/bin/curl", way, "-m", "10", "--noproxy", "", "-x", "http://"+systemProxyAddress, own.URL+"/").Output()
			if string(out) != user+" <nil>" {
				t.Fatalf("this computer's own service, user %s, curl %s: seen as %q (%v)", user, way, out, err)
			}
		}
	}
	real := ofThisComputer
	ofThisComputer = func(netip.Addr) bool { return false }
	t.Cleanup(func() { ofThisComputer = real })
	check("nobody has a PAC", uid, "direct")
	if got := g.leasePACFor(0); got != directPAC {
		t.Fatalf("the system's PAC while nobody has one: %s", got)
	}
	set(exitPAC(proxy))
	check("one user has", uid, "proxy")
	check("one user has", "0", "direct")
	if got := g.leasePACFor(0); !strings.Contains(got, "PROXY "+systemProxyAddress) || strings.Contains(got, proxy) {
		t.Fatalf("the system's PAC: %s", got)
	}
	g.mu.Lock()
	g.dropLeasePAC(conn)
	g.mu.Unlock()
	check("its daemon is away", uid, "")
	check("its daemon is away", "0", "direct")
}
