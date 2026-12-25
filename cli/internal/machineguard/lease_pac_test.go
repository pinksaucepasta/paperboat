package machineguard

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type pacConn struct{ controlConn }

const userPAC = "function FindProxyForURL(url, host) {\n  return 'PROXY 127.0.0.1:1';\n}\n"

func TestLeasePACIsPerUserAndDirectForOthers(t *testing.T) {
	alice, bob := &pacConn{}, &pacConn{}
	g := &guardServer{connections: map[controlConn]string{alice: "501", bob: "502"}}
	if err := g.setLeasePAC(alice, userPAC); err != nil {
		t.Fatal(err)
	}
	if got := g.leasePACFor(501); got != userPAC {
		t.Fatalf("uid 501 PAC = %q", got)
	}
	if got := g.leasePACFor(502); got != directPAC {
		t.Fatalf("uid 502 without a PAC must get DIRECT, got %q", got)
	}
	if err := g.setLeasePAC(alice, ""); err != nil || g.leasePACFor(501) != directPAC {
		t.Fatalf("empty body must withdraw the PAC: %v", err)
	}
}

func TestLeasePACRejectsInvalidBodies(t *testing.T) {
	g := &guardServer{}
	for _, body := range []string{"not a pac", "FindProxyForURL\x00", strings.Repeat("x", maxLeasePACBody) + "FindProxyForURL"} {
		if err := g.setLeasePAC(&pacConn{}, body); err == nil {
			t.Fatalf("accepted %d byte body", len(body))
		}
	}
}

func TestLeasePACHandlerServesAttributedUserOnly(t *testing.T) {
	conn := &pacConn{}
	g := &guardServer{connections: map[controlConn]string{conn: "501"}}
	if err := g.setLeasePAC(conn, userPAC); err != nil {
		t.Fatal(err)
	}
	get := func(method, path string, uid uint32, ownerErr error) (int, string) {
		h := g.leasePACHandler(func(*http.Request) (uint32, error) { return uid, ownerErr })
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		body, _ := io.ReadAll(rec.Body)
		return rec.Code, string(body)
	}
	if code, body := get("GET", leasePACPath, 501, nil); code != 200 || body != userPAC {
		t.Fatalf("attributed user: %d %q", code, body)
	}
	if code, body := get("GET", leasePACPath, 0, errors.New("unattributed")); code != 200 || body != directPAC {
		t.Fatalf("unattributed caller must get DIRECT: %d %q", code, body)
	}
	if code, _ := get("POST", leasePACPath, 501, nil); code != 404 {
		t.Fatalf("POST: %d", code)
	}
	if got := LeasePACURL(); got != "http://127.0.0.1:17391/proxy.pac" {
		t.Fatalf("PAC URL %q", got)
	}
}

// refusing is body as it is served while its hostd is away: another user could take that hostd's port.
func refusing(body string) string {
	return strings.NewReplacer("127.0.0.1:1'", "127.0.0.1:17391'", "127.0.0.1:2'", "127.0.0.1:17391'").Replace(body)
}

// A user's PAC outlives a guard restart and a hostd that went away, until that hostd's user withdraws it. Without the
// hostd it sends the browser to the guard, which refuses.
func TestLeasePACIsKeptUntilWithdrawn(t *testing.T) {
	dir := t.TempDir()
	old, next := &pacConn{}, &pacConn{}
	g := &guardServer{cfg: Config{StateDir: dir}, connections: map[controlConn]string{old: "501", next: "501"}}
	if err := g.setLeasePAC(old, userPAC); err != nil {
		t.Fatal(err)
	}
	delete(g.leasePAC, old) // its connection ended
	if got := g.leasePACFor(501); got == userPAC || got != refusing(userPAC) || g.leasePACFor(502) != directPAC {
		t.Fatalf("after hostd went away: %q", got)
	}
	restarted := &guardServer{cfg: Config{StateDir: dir}}
	if got := restarted.leasePACFor(501); got != refusing(userPAC) {
		t.Fatalf("after a guard restart: %q", got)
	}
	// A handover: the new hostd registers, then the old one withdraws.
	newer := strings.Replace(userPAC, ":1'", ":2'", 1)
	if err := errors.Join(g.setLeasePAC(old, userPAC), g.setLeasePAC(next, newer), g.setLeasePAC(old, "")); err != nil {
		t.Fatal(err)
	}
	if got := restarted.leasePACFor(501); got != refusing(newer) {
		t.Fatalf("the hostd that left took its successor's PAC along: %q", got)
	}
	if err := g.setLeasePAC(next, ""); err != nil || restarted.leasePACFor(501) != directPAC {
		t.Fatalf("withdrawn PAC still served: %v", err)
	}
}
