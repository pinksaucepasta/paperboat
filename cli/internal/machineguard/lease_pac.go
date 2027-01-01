package machineguard

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// Private-tunnel PAC (macOS system proxy). The guard, not a user's daemon, owns the system-wide auto-proxy
// setting: it needs administrator rights and is one setting for every OS user. The guard serves one PAC address on
// loopback; each request is attributed to the connecting socket's uid and answered with the PAC that uid's own
// daemon registered ("tunnel_pac"), so a user's browser is pointed only at that user's tunnel proxy. A browser that is
// open reads a PAC again only when its address changes, so every change of what a user is served gets a new address.

// LeasePACPort is the loopback port of the guard's PAC endpoint.
const LeasePACPort = 17391

const (
	maxLeasePACBody = 32 << 10
	// directPAC is served to a caller with no registered PAC (no daemon, nothing published): it proxies nothing.
	directPAC = "function FindProxyForURL(url, host) {\n  return 'DIRECT';\n}\n"
	// leasePACSettle is how long the guard waits for more changes before it writes the system setting, which makes the
	// browsers of every OS user read their PAC again.
	leasePACSettle = 300 * time.Millisecond
)

// switchWindow is how long after an exit node was turned on the programs that read the PAC are switched: a browser that is
// open reads it at once, or with its next request.
const switchWindow = 30 * time.Second

var leasePACOrigin = "http://127.0.0.1:" + strconv.Itoa(LeasePACPort)

// newLeasePACURL is the next address of the system auto-proxy setting. Every OS user can read it, so it is random: it
// says that something changed, never what or for whom.
func newLeasePACURL() string {
	var revision [32]byte
	_, _ = rand.Read(revision[:]) // never fails (crypto/rand)
	return fmt.Sprintf("%s/proxy-%x.pac", leasePACOrigin, revision)
}

// registeredPAC is one daemon connection's PAC.
type registeredPAC struct {
	conn controlConn
	body string
}

// setLeasePAC records conn's PAC; an empty body withdraws it. Called under g.mu.
func (g *guardServer) setLeasePAC(conn controlConn, body string) error {
	if body != "" && (len(body) > maxLeasePACBody || strings.ContainsRune(body, 0) || !strings.Contains(body, "FindProxyForURL")) {
		return errors.New("invalid private temporary tunnel PAC")
	}
	uid := g.connections[conn]
	before := g.servedPAC(uid)
	at := slices.IndexFunc(g.leasePAC, func(r registeredPAC) bool { return r.conn == conn })
	switch {
	case body == "":
		g.dropLeasePAC(conn)
	case at < 0:
		g.leasePAC = append(g.leasePAC, registeredPAC{conn, body})
	default:
		g.leasePAC[at].body = body
	}
	if armed, ok := g.switches[uid]; ok && armed.pac == "" {
		armed.pac = body
		g.switches[uid] = armed
	} else if ok && armed.pac != body { // for example, the exit node is off again
		delete(g.switches, uid)
	}
	err := g.keepLeasePAC(uid, g.registeredPAC(uid))
	if g.servedPAC(uid) != before {
		if g.systemProxy != nil {
			g.systemProxy(uid, proxyAddressOf(g.registeredPAC(uid)))
		}
		select {
		case g.pacChanged <- struct{}{}:
		default: // a write is due already
		}
	}
	return err
}

func (g *guardServer) dropLeasePAC(conn controlConn) {
	g.leasePAC = slices.DeleteFunc(g.leasePAC, func(r registeredPAC) bool { return r.conn == conn })
}

// registeredPAC is the PAC of uid's newest daemon connection (during a handover the old one is still there), or "".
func (g *guardServer) registeredPAC(uid string) string {
	for _, r := range slices.Backward(g.leasePAC) {
		if g.connections[r.conn] == uid {
			return r.body
		}
	}
	return ""
}

// announceLeasePAC calls write, which changes the address in the system setting, after what a user is served changed.
// Changes close together are one write; a failed write is tried again a few times.
func (g *guardServer) announceLeasePAC(ctx context.Context, settle time.Duration, write func(context.Context) error) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-g.pacChanged:
		}
		for try := 1; ; try++ {
			select {
			case <-ctx.Done():
				return
			case <-time.After(settle * time.Duration(try*try)):
			}
			select {
			case <-g.pacChanged: // this write covers it
			default:
			}
			err := write(ctx)
			if err == nil || ctx.Err() != nil {
				break
			}
			fmt.Fprintf(os.Stderr, "open browsers were not told about a changed private temporary tunnel PAC (attempt %d): %v\n", try, err)
			if try == 5 || errors.Is(err, privateproxyconfig.ErrConflict) { // the user's own change of the setting stays
				break
			}
		}
	}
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

func proxyAddressOf(body string) string {
	return strings.TrimPrefix(proxyAddress.FindString(body), "PROXY ")
}

// leasePACFor is what uid's browser is served.
func (g *guardServer) leasePACFor(uid uint32) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.servedPAC(strconv.FormatUint(uint64(uid), 10))
}

// servedPAC is the PAC uid's program gets: root's is the system's own reader (SystemPAC). Called under g.mu.
func (g *guardServer) servedPAC(uid string) string {
	if uid == "0" && g.systemProxy != nil {
		return g.systemPAC()
	}
	return g.userPAC(uid)
}

// userPAC is the PAC of uid's daemon connection, else the one kept for uid, or directPAC. While that daemon is away
// its proxy's port is free for any user of the computer to take: the kept PAC names the guard's own port instead, which
// proxies nothing, so the browser is refused. Called under g.mu.
func (g *guardServer) userPAC(uid string) string {
	if body := g.registeredPAC(uid); body != "" {
		return body
	}
	if g.cfg.StateDir != "" {
		if body, err := os.ReadFile(g.keptPAC(uid)); err == nil && len(body) <= maxLeasePACBody {
			return proxyAddress.ReplaceAllString(string(body), "PROXY 127.0.0.1:"+strconv.Itoa(LeasePACPort))
		}
	}
	return directPAC
}

// leasePACHandler answers a GET of any address the setting has had, for the uid owner names: a browser may still hold
// the one before. An unattributed caller gets directPAC.
func (g *guardServer) leasePACHandler(owner func(*http.Request) (uint32, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !httptransport.IsOwnPAC(leasePACOrigin+r.URL.Path) {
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

// armedSwitch is one user's exit node just turned on: until then the programs that read its PAC, the next one registered,
// are switched (EndDirect).
type armedSwitch struct {
	pac   string
	until time.Time
	keep  []netip.Prefix
}

// armSwitch has the programs of uid that read the PAC from here next switched: here the guard serves it, not hostd.
func (g *guardServer) armSwitch(uid string, keep []netip.Prefix) error {
	if len(keep) > maxKeptNetworks {
		return errTooManyKept
	}
	if g.switches == nil {
		g.switches = map[string]armedSwitch{}
	}
	g.switches[uid] = armedSwitch{until: time.Now().Add(switchWindow), keep: keep}
	return nil
}
