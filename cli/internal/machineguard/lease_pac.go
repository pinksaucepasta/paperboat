package machineguard

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// Private-tunnel PAC (macOS system proxy). The guard, not a user's daemon, owns the system-wide auto-proxy
// setting: it needs administrator rights and is one setting for every OS user. The guard serves one PAC URL on
// loopback; each request is attributed to the connecting socket's uid and answered with the PAC that uid's own
// daemon registered ("tunnel_pac"), so a user's browser is pointed only at that user's tunnel proxy.

// LeasePACPort is the loopback port of the guard's PAC endpoint.
const LeasePACPort = 17391

const (
	leasePACPath    = "/proxy.pac"
	maxLeasePACBody = 32 << 10
	// directPAC is served to a caller with no registered PAC (no daemon, nothing published): it proxies nothing.
	directPAC = "function FindProxyForURL(url, host) {\n  return 'DIRECT';\n}\n"
)

// LeasePACURL is the one URL the system auto-proxy setting points at.
func LeasePACURL() string {
	return "http://127.0.0.1:" + strconv.Itoa(LeasePACPort) + leasePACPath
}

// setLeasePAC records conn's PAC; an empty body withdraws it. Called under g.mu.
func (g *guardServer) setLeasePAC(conn controlConn, body string) error {
	uid := g.connections[conn]
	if body == "" {
		delete(g.leasePAC, conn)
		for other := range g.leasePAC { // a hostd that hands over withdraws after its successor registered
			if g.connections[other] == uid {
				return nil
			}
		}
		return g.keepLeasePAC(uid, "")
	}
	if len(body) > maxLeasePACBody || strings.ContainsRune(body, 0) || !strings.Contains(body, "FindProxyForURL") {
		return errors.New("invalid private temporary tunnel PAC")
	}
	if g.leasePAC == nil {
		g.leasePAC = map[controlConn]string{}
	}
	g.leasePAC[conn] = body
	return g.keepLeasePAC(uid, body)
}

// keptPAC is the file a user's PAC is kept in: until their hostd withdraws it, a restart of the guard or of hostd must
// not send their browser direct past an exit node.
func (g *guardServer) keptPAC(uid string) string {
	return filepath.Join(g.cfg.StateDir, "tunnel-pac-"+uid)
}

func (g *guardServer) keepLeasePAC(uid, body string) error {
	if g.cfg.StateDir == "" || uid == "" {
		return nil
	}
	path := g.keptPAC(uid)
	if body == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if known, err := os.ReadFile(path); err == nil && string(known) == body {
		return nil
	}
	return atomicfile.Write(path, []byte(body), atomicfile.CurrentOwnerOptions(0o600))
}

// proxyAddress is a user's proxy in their PAC.
var proxyAddress = lazyre.New(`PROXY 127\.0\.0\.1:[0-9]+`)

// leasePACFor is the PAC of uid's daemon connection, else the one kept for uid, or directPAC. While that daemon is away
// its proxy's port is free for any user of the computer to take: the kept PAC names the guard's own port instead, which
// proxies nothing, so the browser is refused.
func (g *guardServer) leasePACFor(uid uint32) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	want := strconv.FormatUint(uint64(uid), 10)
	for conn, body := range g.leasePAC {
		if g.connections[conn] == want {
			return body
		}
	}
	if g.cfg.StateDir != "" {
		if body, err := os.ReadFile(g.keptPAC(want)); err == nil && len(body) <= maxLeasePACBody {
			return proxyAddress.ReplaceAllString(string(body), "PROXY 127.0.0.1:"+strconv.Itoa(LeasePACPort))
		}
	}
	return directPAC
}

// leasePACHandler answers GET /proxy.pac for the uid owner names; an unattributed caller gets directPAC.
func (g *guardServer) leasePACHandler(owner func(*http.Request) (uint32, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != leasePACPath {
			http.NotFound(w, r)
			return
		}
		body := directPAC
		if uid, err := owner(r); err == nil {
			body = g.leasePACFor(uid)
		}
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write([]byte(body))
	})
}
