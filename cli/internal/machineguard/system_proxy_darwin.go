//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"sync"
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
}

// startSystemProxy serves the proxy, and from then on its PAC.
func (g *guardServer) startSystemProxy() (func(), error) {
	listener, err := net.Listen("tcp4", systemProxyAddress)
	if err != nil {
		return nil, err
	}
	p := &systemProxy{guard: g, listener: listener, direct: make(chan net.Conn), done: make(chan struct{}), open: map[uint32]int{}}
	server := &http.Server{
		Handler: http.HandlerFunc(serveDirect),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, leaseConnKey{}, c.(*ownedConn).uid)
		},
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	go func() {
		defer safego.Report()
		_ = server.Serve(p)
	}()
	go p.accept()
	g.mu.Lock()
	g.systemProxy = true
	g.mu.Unlock()
	return func() { _ = listener.Close(); _ = server.Close() }, nil
}

// ownedConn is a connection of uid's program.
type ownedConn struct {
	*net.TCPConn
	uid  uint32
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
	conn := &ownedConn{TCPConn: accepted, uid: uid, gone: func() { p.leave(uid) }}
	owner := strconv.FormatUint(uint64(uid), 10)
	address, known := p.guard.proxyOf(owner)
	switch {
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
	remote, err := dialAs(ctx, uid, address)
	cancel()
	if err != nil {
		_ = conn.Close()
		return
	}
	copyBothWays(conn, conn, remote)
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

func (p *systemProxy) leave(uid uint32) {
	p.mu.Lock()
	defer p.mu.Unlock()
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

// serveDirect connects a program of a user without a PAC as it would connect itself.
func serveDirect(w http.ResponseWriter, r *http.Request) {
	uid := r.Context().Value(leaseConnKey{}).(uint32)
	if r.Method != http.MethodConnect {
		if r.URL.Scheme != "http" || r.URL.Host == "" {
			http.Error(w, "a proxy request is needed", http.StatusBadRequest)
			return
		}
		transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, address string) (net.Conn, error) { return dialAs(ctx, uid, address) }}
		(&httputil.ReverseProxy{Rewrite: func(*httputil.ProxyRequest) {}, Transport: transport, FlushInterval: -1}).ServeHTTP(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), systemDialTimeout)
	defer cancel()
	remote, err := dialAs(ctx, uid, r.Host)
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

// dialAs connects to address with a socket that is uid's, so that the far end on this computer and the firewall see that user.
func dialAs(ctx context.Context, uid uint32, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	account, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return nil, err
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, err
	}
	found, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	err = errors.New("no address")
	for _, ip := range found {
		var conn net.Conn
		if conn, err = dialOneAs(ctx, uid, uint32(gid), net.JoinHostPort(ip.Unmap().String(), port)); err == nil {
			return conn, nil
		}
	}
	return nil, err
}

// dialOneAs makes the socket on a thread that has taken uid's identity (settid, as macOS's own file servers do).
func dialOneAs(ctx context.Context, uid, gid uint32, address string) (net.Conn, error) {
	const none = ^uint32(100) // KAUTH_UID_NONE, KAUTH_GID_NONE: back to the process's own
	runtime.LockOSThread()
	if uid != 0 {
		if err := setThreadIdentity(uid, gid); err != nil {
			runtime.UnlockOSThread()
			return nil, err
		}
	}
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address) // one address: on this thread
	if uid != 0 {
		if back := setThreadIdentity(none, none); back != nil {
			fmt.Fprintf(os.Stderr, "a thread kept a user's identity and is given up: %v\n", back)
			return conn, err // still locked: it ends with this goroutine
		}
	}
	runtime.UnlockOSThread()
	return conn, err
}

func setThreadIdentity(uid, gid uint32) error {
	//lint:ignore SA1019 x/sys has no wrapper for settid; only the SYS_ constants are deprecated
	if _, _, errno := unix.Syscall(unix.SYS_SETTID, uintptr(uid), uintptr(gid), 0); errno != 0 {
		return errno
	}
	return nil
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
		return strings.TrimPrefix(proxyAddress.FindString(body), "PROXY "), true
	}
	if g.cfg.StateDir == "" {
		return "", false
	}
	_, err := os.Stat(g.keptPAC(uid))
	return "", !os.IsNotExist(err)
}
