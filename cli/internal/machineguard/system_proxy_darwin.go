//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	systemProxyPerUser = 1024 // connections of one user at a time
	systemDialTimeout  = 15 * time.Second
)

// systemProxy is the proxy of SystemPAC.
type systemProxy struct {
	guard    *guardServer
	listener net.Listener
	direct   chan net.Conn // for the HTTP proxy of users without a PAC
	done     chan struct{}
	mu       sync.Mutex
	open     map[uint32]int
	proxied  map[*ownedConn]string // the daemon's proxy each one goes to, "" for directly
}

// startSystemProxy serves the proxy, and from then on its PAC.
func (g *guardServer) startSystemProxy() (func(), error) {
	listener, err := net.Listen("tcp4", systemProxyAddress)
	if err != nil {
		return nil, err
	}
	p := &systemProxy{guard: g, listener: listener, direct: make(chan net.Conn), done: make(chan struct{}), open: map[uint32]int{}, proxied: map[*ownedConn]string{}}
	server := &http.Server{
		Handler:           http.HandlerFunc(serveDirect),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, directUserKey{}, c.(*ownedConn).uid)
		},
	}
	go func() {
		defer safego.Report()
		_ = server.Serve(p)
	}()
	go p.accept()
	g.mu.Lock()
	g.systemProxy = p.endFormer
	g.mu.Unlock()
	return func() { _ = listener.Close(); _ = server.Close() }, nil
}

// ownedConn counts for its user (admit) until it is closed.
type ownedConn struct {
	*net.TCPConn
	uid  string
	once sync.Once
	gone func()
}

func (c *ownedConn) Close() error {
	c.once.Do(c.gone)
	return c.TCPConn.Close()
}

func (p *systemProxy) accept() {
	defer safego.Report()
	defer close(p.done)
	for {
		conn, err := p.listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			//paperboat:allow-source-policy sleep owner=machineguard reason=bounded-accept-retry-pacing
			time.Sleep(50 * time.Millisecond)
			continue
		}
		go func() {
			defer safego.Report()
			p.route(conn.(*net.TCPConn))
		}()
	}
}

// route gives conn to the proxy of the user whose program it is.
func (p *systemProxy) route(accepted *net.TCPConn) {
	tuple, err := clientTuple(accepted)
	var uid uint32
	if err == nil {
		uid, err = attributeAccepted(accepted, tuple, platformLookupOwners, true)
	}
	if err != nil || !p.admit(uid) {
		_ = accepted.Close()
		return
	}
	owner := strconv.FormatUint(uint64(uid), 10)
	conn := &ownedConn{TCPConn: accepted, uid: owner}
	conn.gone = func() { p.leave(uid, conn) }
	address, known := p.guard.proxyOf(owner)
	p.mu.Lock()
	p.proxied[conn] = address
	p.mu.Unlock()
	now, still := p.guard.proxyOf(owner)
	switch {
	case now != address || still != known: // changed before endFormer knew conn
		_ = conn.Close()
		return
	case !known:
		select {
		case p.direct <- conn:
		case <-p.done:
			_ = conn.Close()
		}
		return
	case address == "":
		_ = conn.Close()
		return
	}
	p.guard.switchProxied(owner, tuple)
	ctx, cancel := context.WithTimeout(context.Background(), systemDialTimeout)
	remote, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	cancel()
	if err != nil {
		_ = conn.Close()
		return
	}
	copyBothWays(conn, conn, remote)
}

// endFormer ends uid's connections to another proxy than address ("" is directly): a program would go on sending requests over them.
func (p *systemProxy) endFormer(uid, address string) {
	p.mu.Lock()
	var former []*ownedConn
	for conn, to := range p.proxied {
		if conn.uid == uid && to != address {
			former = append(former, conn)
		}
	}
	p.mu.Unlock()
	for _, conn := range former {
		_ = conn.Close()
	}
}

func (p *systemProxy) admit(uid uint32) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open[uid] >= systemProxyPerUser {
		return false
	}
	p.open[uid]++
	return true
}

func (p *systemProxy) leave(uid uint32, conn *ownedConn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.proxied, conn)
	if p.open[uid]--; p.open[uid] == 0 {
		delete(p.open, uid)
	}
}

// Accept, Close and Addr make p the listener of the HTTP proxy for users without a PAC.
func (p *systemProxy) Accept() (net.Conn, error) {
	select {
	case conn := <-p.direct:
		return conn, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}
func (p *systemProxy) Close() error   { return p.listener.Close() }
func (p *systemProxy) Addr() net.Addr { return p.listener.Addr() }

// serveDirect connects a program of a user without a PAC where it would connect itself.
func serveDirect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		if r.URL.Scheme != "http" || r.URL.Host == "" {
			http.Error(w, "a proxy request is needed", http.StatusBadRequest)
			return
		}
		transport := &http.Transport{DisableKeepAlives: true, DialContext: dialDirect}
		(&httputil.ReverseProxy{Rewrite: func(*httputil.ProxyRequest) {}, Transport: transport, FlushInterval: -1}).ServeHTTP(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), systemDialTimeout)
	defer cancel()
	remote, err := dialDirect(ctx, "tcp", r.Host)
	if err != nil {
		http.Error(w, "the address does not answer", http.StatusBadGateway)
		return
	}
	local, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		_ = remote.Close()
		return
	}
	if _, err := io.WriteString(local, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = local.Close()
		_ = remote.Close()
		return
	}
	copyBothWays(local, buffered, remote)
}

// copyBothWays copies until both ends are done. from is what local sends.
func copyBothWays(local net.Conn, from io.Reader, remote net.Conn) {
	half := func(to net.Conn, from io.Reader) {
		if _, err := io.Copy(to, from); err != nil {
			_ = to.Close()
		} else if closer, ok := to.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		}
	}
	sent := make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(sent)
		half(remote, from)
	}()
	half(local, remote)
	<-sent
	_ = local.Close()
	_ = remote.Close()
}

// directUserKey holds the uid whose program a request of the direct proxy is from.
type directUserKey struct{}

// dialDirect connects for a user without a PAC. The far end sees root; this computer's own services, which may trust that,
// are connected to as the user.
func dialDirect(ctx context.Context, _, address string) (net.Conn, error) {
	var own atomic.Pointer[netip.AddrPort]
	dialer := net.Dialer{Timeout: systemDialTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		to, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		if ofThisComputer(to.Addr().Unmap()) {
			own.Store(&to)
			return errOfThisComputer
		}
		return nil
	}}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	to := own.Load()
	uid, known := ctx.Value(directUserKey{}).(string)
	if err == nil || to == nil || !known {
		return conn, err
	}
	return dialAs(uid, *to)
}

var errOfThisComputer = errors.New("the address is this computer's own")

// userConn is a connection a process of the user holds.
type userConn struct {
	*net.UnixConn
	process *os.Process
}

func (c userConn) Close() error {
	_ = c.process.Kill()
	return c.UnixConn.Close()
}

// dialAs connects to an address of this computer as uid: on macOS a socket is its process's, so a process of theirs makes it.
func dialAs(uid string, to netip.AddrPort) (net.Conn, error) {
	account, err := user.LookupId(uid)
	if err != nil {
		return nil, err
	}
	userID, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return nil, err
	}
	groupID, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, err
	}
	syscall.ForkLock.RLock()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(pair[0])
		unix.CloseOnExec(pair[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, err
	}
	ours, theirs := os.NewFile(uintptr(pair[0]), "user connection"), os.NewFile(uintptr(pair[1]), "user connection")
	defer theirs.Close()
	conn, err := net.FileConn(ours)
	_ = ours.Close()
	if err != nil {
		return nil, err
	}
	command := exec.Command("/usr/bin/nc", "-n", "-G", strconv.Itoa(int(systemDialTimeout/time.Second)), to.Addr().String(), strconv.Itoa(int(to.Port())))
	command.Dir, command.Env = "/", []string{}
	command.Stdin, command.Stdout = theirs, theirs
	command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(userID), Gid: uint32(groupID)}}
	if err := command.Start(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	go func() {
		defer safego.Report()
		_ = command.Wait()
	}()
	return userConn{conn.(*net.UnixConn), command.Process}, nil
}

// ofThisComputer is replaced in a test.
var ofThisComputer = func(ip netip.Addr) bool {
	own, err := net.InterfaceAddrs()
	return err != nil || ip.IsLoopback() || ip.IsUnspecified() || slices.ContainsFunc(own, func(a net.Addr) bool {
		prefix, err := netip.ParsePrefix(a.String())
		return err != nil || prefix.Addr().WithZone("") == ip.WithZone("")
	})
}

// switchProxied switches uid's program at the client end of tuple: it connects through the guard's proxy and never read the PAC.
func (g *guardServer) switchProxied(uid string, tuple socketTuple) {
	if due, ok := g.armed()[uid]; ok {
		_ = EndDirect(uid, tuple.Source, tuple.Destination, due.keep) // notes its failure
	}
}

// switchWebKit switches the web pages on the system's own browser engine once the system has read the PAC for them: one that is
// quiet makes no new connection.
func (g *guardServer) switchWebKit() {
	for uid, due := range g.armed() {
		runs, err := webKitPrograms(uid)
		noteStillDirect(uid, err)
		for _, run := range runs {
			endDirectSoon(uid, run, due.keep)
		}
	}
}

// webKitPrograms is uid's network processes of the system's browser engine (com.apple.WebKit.Networking) with a connection open.
func webKitPrograms(uid string) ([]programRun, error) {
	pids := map[uint32]bool{}
	for _, tcp := range []bool{true, false} {
		if err := eachPCB(tcp, func(p pcb) {
			if strconv.FormatUint(uint64(p.uid), 10) == uid {
				pids[p.pid] = true
			}
		}); err != nil {
			return nil, err
		}
	}
	var runs []programRun
	for pid := range pids {
		process, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid))
		if err == nil && unix.ByteSliceToString(process.Proc.P_comm[:]) == "com.apple.WebKit" { // the system cuts names to 16 bytes
			runs = append(runs, programRun{pid: pid, started: uint64(process.Proc.P_starttime.Nano())})
		}
	}
	return runs, nil
}

// armed is the users' exit nodes turned on a moment ago whose PAC is registered.
func (g *guardServer) armed() map[string]armedSwitch {
	g.mu.Lock()
	defer g.mu.Unlock()
	maps.DeleteFunc(g.switches, func(_ string, s armedSwitch) bool { return time.Now().After(s.until) })
	due := maps.Clone(g.switches)
	maps.DeleteFunc(due, func(_ string, s armedSwitch) bool { return s.pac == "" })
	return due
}

// proxyOf is the proxy of uid's daemon; "" with known set while that daemon is away: uid's programs are refused, not sent
// directly. known is false for a user without a PAC.
func (g *guardServer) proxyOf(uid string) (address string, known bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if body := g.registeredPAC(uid); body != "" {
		return proxyAddressOf(body), true
	}
	if g.cfg.StateDir == "" {
		return "", false
	}
	_, err := os.Stat(g.keptPAC(uid))
	return "", !os.IsNotExist(err)
}
