//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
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
	t.Run("Chrome", func(t *testing.T) { followsTheExitNode(t, (*browsertest.Site).OpenChrome, nil) })
	t.Run("Safari", func(t *testing.T) {
		followsTheExitNode(t, (*browsertest.Site).OpenSafari, (*browsertest.Site).NewSafariTab)
	})
}

func followsTheExitNode(t *testing.T, open, newTab func(*browsertest.Site, testing.TB)) {
	uid, _ := strconv.Atoi(os.Getenv("SUDO_UID"))
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Geteuid() != 0 || uid == 0 {
		t.Skip("setting the proxy needs root on a CI machine")
	}
	if out, err := exec.Command("/sbin/ifconfig", "lo0", "alias", openBrowserIP, "netmask", "255.255.255.255").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("/sbin/ifconfig", "lo0", "-alias", openBrowserIP).Run() })
	site := browsertest.NewSite(t, openBrowserIP)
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
	register(directPAC)
	open(site, t)
	if _, err := site.WaitNext(browsertest.Tick, browsertest.Direct, 3, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Second) // past Chromium's first look at a PAC it knows (8 s); the next is 32 s later
	for _, step := range []struct{ name, body, way, left string }{
		{"on", on, browsertest.Exit, browsertest.Direct},
		{"another", other, browsertest.OtherExit, browsertest.Exit},
		{"off", directPAC, browsertest.Direct, browsertest.OtherExit},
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
			tabs := site.Started(browsertest.Tab, step.way)
			newTab(site, t)
			if _, err := site.WaitNext(browsertest.Tab, step.way, tabs, 15*time.Second); err != nil {
				t.Fatalf("exit node %s: a new tab: %v", step.name, err)
			}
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

// The guard's proxy gives a program's connection to the proxy of its user, as that user; a user without a PAC goes directly,
// also as itself, and one whose daemon is away nowhere.
func TestSystemProxyKeepsUsersApart(t *testing.T) {
	uid := os.Getenv("SUDO_UID")
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Geteuid() != 0 || uid == "" {
		t.Skip("takes the identity of users: root on a CI machine")
	}
	site := func(name string) string { // answers with its name and the user who connects
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tuple, err := clientTuple(r.Context().Value(leaseConnKey{}).(net.Conn))
			owner, ownerErr := attributeOwner(tuple, platformLookupOwners)
			fmt.Fprintf(w, "%s %d %v", name, owner, errors.Join(err, ownerErr))
		}))
		server.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, leaseConnKey{}, c)
		}
		server.Start()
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
	get := func(user string) string {
		out, _ := exec.Command("/usr/bin/sudo", "-n", "-u", "#"+user, "/usr/bin/curl", "-s", "-m", "10", "--noproxy", "", "-x", "http://"+systemProxyAddress, "http://"+direct+"/").Output()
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
		if got := get(user); got != want {
			t.Fatalf("%s, user %s: %q, want %q", when, user, got, want)
		}
	}
	check("nobody has a PAC", uid, "direct "+uid+" <nil>")
	if got := g.leasePACFor(0); got != directPAC {
		t.Fatalf("the system's PAC while nobody has one: %s", got)
	}
	set(exitPAC(proxy))
	check("one user has", uid, "proxy "+uid+" <nil>")
	check("one user has", "0", "direct 0 <nil>")
	if got := g.leasePACFor(0); !strings.Contains(got, "PROXY "+systemProxyAddress) || strings.Contains(got, proxy) {
		t.Fatalf("the system's PAC: %s", got)
	}
	g.mu.Lock()
	g.dropLeasePAC(conn)
	g.mu.Unlock()
	check("its daemon is away", uid, "")
	check("its daemon is away", "0", "direct 0 <nil>")
}
