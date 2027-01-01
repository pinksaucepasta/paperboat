package privatetunnelproxy

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// The proxies are one OS user's: a loopback port is open to every local user, and each connection opens a
// stream under hostd's machine session. So every connection must come from the user that runs this hostd. The
// owner is found from the kernel by the connection's tuple, with the guard's attribution
// (machineguard.ConnectionOwnerUID); anything else is refused and counted by reason.

var errPeerOtherUser = errors.New("the connecting process belongs to another user")

// errOwnIdentityUnknown: this process's own SID could not be read, so no peer can be compared with it.
var errOwnIdentityUnknown = errors.New("this process's own user could not be read")

const (
	refusalOtherUser    = "other_user"
	refusalLookupFailed = "lookup_failed"
)

// platformPeerOwner (a uid) or platformPeerSID (Windows) is nil where the platform has no attribution (see peer_other.go).
var (
	platformPeerOwner func(net.Conn) (uint32, error)
	platformPeerSID   func(net.Conn) (string, error)
)

type peerGate struct {
	owner    func(net.Conn) (uint32, error)
	uid      uint32
	guard    bool                           // macOS: root may connect too: the machine guard brings this user's programs (SystemPAC)
	ownerSID func(net.Conn) (string, error) // Windows: the owner is a SID, which a uint32 cannot hold
	sid      string
	mu       sync.Mutex
	refused  map[string]uint64
	reported map[string]time.Time // when each reason was last reported
}

// refusalReportEvery is how often one reason is reported: another local user can be refused thousands of times a second.
const refusalReportEvery = time.Minute

func newPeerGate() *peerGate {
	return &peerGate{owner: platformPeerOwner, uid: uint32(os.Geteuid()), ownerSID: platformPeerSID, sid: platformOwnSID()}
}

func (g *peerGate) enforced() bool { return g.owner != nil || g.ownerSID != nil }

// allow reports whether conn's peer is the owning user, counting a refusal by reason.
func (g *peerGate) allow(conn net.Conn) bool {
	if !g.enforced() {
		return true
	}
	// A peer from another host can only reach a listener the user bound to a network address (--listen 0.0.0.0): that
	// choice opens it to the network, as ssh -L with a bind address does. Local peers are still held to the owning user.
	if addr, ok := conn.RemoteAddr().(*net.TCPAddr); ok && !addr.IP.IsLoopback() && !isLocalAddress(addr.IP) {
		return true
	}
	var err error
	other := false
	if g.ownerSID != nil {
		var sid string
		sid, err = g.ownerSID(conn)
		other = sid != g.sid
	} else {
		var uid uint32
		uid, err = g.owner(conn)
		other = uid != g.uid && !(g.guard && uid == 0)
	}
	reason := ""
	switch {
	case err != nil:
		reason = peerRefusalReason(err)
	case other && g.ownerSID != nil && g.sid == "":
		reason, err = refusalLookupFailed, errOwnIdentityUnknown
	case other:
		reason = refusalOtherUser
	default:
		return true
	}
	g.mu.Lock()
	if g.refused == nil {
		g.refused, g.reported = map[string]uint64{}, map[string]time.Time{}
	}
	g.refused[reason]++
	last, seen := g.reported[reason]
	report := !seen || time.Since(last) >= refusalReportEvery
	if report {
		g.reported[reason] = time.Now()
	}
	g.mu.Unlock()
	if !report {
		return false
	}
	// A refused connection is closed before any stream: the client sees only a reset. Another user's process
	// reaching the loopback port is the gate working, so it is counted and logged; a gate that cannot tell (the
	// peer or our own user is unknown) is ours to fix and is reported.
	if err == nil {
		errorreport.Current().ObserveFailure(context.Background(), "pb", "connect", "listener_accept", "private_access_peer_other_user", errPeerOtherUser)
		return false
	}
	errorreport.Current().CaptureFailure(context.Background(), "pb", "connect", "listener_accept", "private_access_peer_"+reason, err)
	return false
}

func (g *peerGate) refusals() map[string]uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]uint64, len(g.refused))
	for reason, n := range g.refused {
		out[reason] = n
	}
	return out
}

// Refusals reports the connections refused so far, by reason.
func (p *AccessProxy) Refusals() map[string]uint64 { return p.gate.refusals() }

// Refusals reports the connections refused so far, by reason.
func (p *Proxy) Refusals() map[string]uint64 { return p.gate.refusals() }

// ownerChecks bounds the connections whose owner is being looked up. Those only wait (for a shared scan, or for a second
// look at a connection that is gone); with 64 of them another user's closed connections held the owner's up for 2.7 s.
const ownerChecks = 512

// ownerListener gives out only connections of the owning user. It sits below the connection limit, so another user of
// the computer cannot fill the proxy with connections that say nothing, and it looks owners up side by side, so that
// connections whose owner is hard to find do not hold up the owner's.
type ownerListener struct {
	net.Listener
	gate   *peerGate
	owned  chan net.Conn
	failed chan error
	done   chan struct{}
}

func newOwnerListener(listener net.Listener, gate *peerGate) *ownerListener {
	l := &ownerListener{Listener: listener, gate: gate, owned: make(chan net.Conn), failed: make(chan error), done: make(chan struct{})}
	go l.accept()
	return l
}

func (l *ownerListener) accept() {
	defer safego.Report()
	defer close(l.done)
	checks := make(chan struct{}, ownerChecks)
	for {
		conn, err := l.Listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil { // the server waits and asks again after a temporary failure
			select {
			case l.failed <- err:
			case <-time.After(time.Second): // nobody asks: the server may be gone
			}
			continue
		}
		checks <- struct{}{}
		go func() {
			defer safego.Report()
			defer func() { <-checks }()
			if !l.gate.allow(conn) {
				_ = conn.Close()
				return
			}
			select {
			case l.owned <- conn:
			case <-l.done:
				_ = conn.Close()
			}
		}()
	}
}

func (l *ownerListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.owned:
		return conn, nil
	case err := <-l.failed:
		return nil, err
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// isLocalAddress reports whether ip is one of this computer's own addresses: a connection from it is a local process
// (another user's, perhaps), which the owner check still covers.
func isLocalAddress(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true // unknown: keep the owner check
	}
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok && network.IP.Equal(ip) {
			return true
		}
	}
	return false
}
