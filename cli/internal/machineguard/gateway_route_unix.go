//go:build linux || darwin

package machineguard

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// One host gateway routed by the caller's uid (PLAN 3b multi-account hosts, F23-01; Linux and macOS). The guard owns one listener
// per gateway port. Each OS user's daemon registers a route for the port and receives one end of a socket pair;
// every accepted connection is attributed to the connecting socket's uid (attributeConnection, fail closed) and
// its descriptor is passed over that uid's pair. The daemon routes by Host/SNI among its own routes only.
const gatewayRouting = true

type sharedGateway struct {
	port     int // the port clients connect to (browser URLs)
	listener net.Listener
	mu       sync.Mutex
	routes   map[uint32]*gatewayRoute
	slots    chan struct{}
	lookup   lookupOwners
	release  func(*sharedGateway) // called once the last route is closed, under the guard lock
	stored   bool                 // the next guard process inherits the listener
	serving  bool                 // the accept loop runs; an inherited gateway waits for its first route
}

// listenPort is the port the listener really holds: port, or the free high port a nat rule redirects it to.
func (s *sharedGateway) listenPort() int {
	if addr, ok := s.listener.Addr().(*net.TCPAddr); ok && addr.Port != 0 {
		return addr.Port
	}
	return s.port
}

// gatewayRoute is one uid's registration on a gateway port. It stands in a lease as its listener: File gives the
// daemon its end of the pair once, Close withdraws the route.
type gatewayRoute struct {
	gateway   *sharedGateway
	uid       uint32
	conn      *net.UnixConn
	daemonEnd *os.File
	closeOnce sync.Once
}

// routeGateway registers uid on the gateway port, opening the shared listener on first use. Called under g.mu.
func (g *guardServer) routeGateway(ctx context.Context, uid string, port int) (*gatewayRoute, error) {
	owner, err := strconv.ParseUint(uid, 10, 32)
	if err != nil {
		return nil, errors.New("invalid Unix guard owner")
	}
	gateway := g.gateways[port]
	if gateway == nil {
		// A free port: the guard's nat/rdr rule sends the gateway address there (portRedirects).
		bind := "0"
		if directBind.Load() { // no nat rule to send the gateway port to a free one
			bind = strconv.Itoa(port)
		}
		listener, err := listenProtected(ctx, net.JoinHostPort(splitdns.BrowserGatewayIP, bind), g.cfg.LoopbackCIDR)
		if err != nil {
			return nil, err
		}
		gateway = g.newSharedGateway(port, listener, false)
	}
	if !gateway.serving {
		// An inherited gateway held its backlog until a daemon registered: start accepting, and drop the
		// placeholder lease that kept its rule while nobody owned it.
		gateway.serving = true
		delete(g.leases, gatewayRouteKey(net.JoinHostPort(splitdns.BrowserGatewayIP, strconv.Itoa(port)), inheritedGatewayKey))
		go gateway.serve()
	}
	route, err := gateway.addRoute(uint32(owner))
	if err != nil {
		gateway.closeIfUnused()
		return nil, err
	}
	return route, nil
}

// inheritedGatewayKey is the lease key suffix of the placeholder for a gateway inherited from the previous guard
// process (the placeholder itself is owned by uid 0, only for the rule parser; it is never routed).
const inheritedGatewayKey = "inherited"

// newSharedGateway registers the shared listener of a gateway port and keeps it for the next guard process.
func (g *guardServer) newSharedGateway(port int, listener net.Listener, inherited bool) *sharedGateway {
	gateway := &sharedGateway{port: port, listener: listener, routes: map[uint32]*gatewayRoute{}, slots: make(chan struct{}, maxGatewayAttributions), lookup: platformLookupOwners, release: func(s *sharedGateway) {
		if g.gateways[s.port] == s {
			delete(g.gateways, s.port)
		}
		forgetGateway(s)
	}}
	if g.gateways == nil {
		g.gateways = map[int]*sharedGateway{}
	}
	g.gateways[port] = gateway
	gateway.stored = inherited // in the store already
	gateway.store()
	return gateway
}

// store keeps the shared socket for the next guard; one that cannot be stored serves, and is tried again (storeRest).
func (s *sharedGateway) store() {
	if !s.stored {
		s.stored = storeGateway(s) == nil
	}
}

// addRoute registers uid on the gateway with a new socket pair.
func (s *sharedGateway) addRoute(uid uint32) (*gatewayRoute, error) {
	pair, err := socketpairCloexec()
	if err != nil {
		return nil, err
	}
	guardFile := os.NewFile(uintptr(pair[0]), "paperboat-gateway-route")
	defer guardFile.Close()
	conn, err := net.FileConn(guardFile)
	if err != nil {
		unix.Close(pair[1])
		return nil, err
	}
	route := &gatewayRoute{gateway: s, uid: uid, conn: conn.(*net.UnixConn), daemonEnd: os.NewFile(uintptr(pair[1]), "paperboat-gateway-daemon")}
	s.mu.Lock()
	s.routes[uid] = route
	s.mu.Unlock()
	return route, nil
}

func (s *sharedGateway) closeIfUnused() {
	s.mu.Lock()
	empty := len(s.routes) == 0
	s.mu.Unlock()
	if empty {
		_ = shutdownListener(s.listener)
		s.release(s)
	}
}

func (s *sharedGateway) route(uid uint32) (*gatewayRoute, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	route, ok := s.routes[uid]
	return route, ok
}

// handoff attributes one accepted connection and passes it to its uid's daemon; anything else is refused.
func (s *sharedGateway) handoff(accepted net.Conn) {
	defer accepted.Close()
	if usermode.Enabled() {
		uid, route, err := checkCaller(accepted, s.lookup, socketHeldHere, s.route)
		if err != nil {
			refuseCaller(accepted.LocalAddr(), uid, err)
			return
		}
		s.pass(route, accepted)
		return
	}
	_, route, err := attributeConnection(accepted, uint16(s.port), s.lookup, s.route)
	if err != nil {
		countGatewayRefusal(attributionRefusalReason(err), s.port, err)
		if s.port == 80 {
			refuseGatewayHTTP(accepted)
		}
		return
	}
	s.pass(route, accepted)
}

// pass gives an accepted connection to the route's daemon.
func (s *sharedGateway) pass(route *gatewayRoute, accepted net.Conn) {
	file, err := accepted.(*net.TCPConn).File()
	if err != nil {
		countGatewayRefusal(refusalHandoffFailed, s.port, err)
		return
	}
	defer file.Close()
	if err := route.pass(file); err != nil {
		countGatewayRefusal(refusalHandoffFailed, s.port, err)
		route.Close() // the daemon stopped reading its pair: it is gone
	}
}

func (r *gatewayRoute) pass(file *os.File) error {
	if err := r.conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	fd, err := socketDescriptor(file)
	if err != nil {
		return err
	}
	n, _, err := r.conn.WriteMsgUnix([]byte{1}, unix.UnixRights(fd), nil)
	if err == nil && n != 1 {
		err = io.ErrShortWrite
	}
	return err
}

// File hands the daemon its end of the pair; the caller closes it after sending.
func (r *gatewayRoute) File() (*os.File, error) {
	if r.daemonEnd == nil {
		return nil, errors.New("gateway route was already handed over")
	}
	file := r.daemonEnd
	r.daemonEnd = nil
	return file, nil
}

func (r *gatewayRoute) Close() error {
	r.closeOnce.Do(func() {
		r.gateway.mu.Lock()
		if r.gateway.routes[r.uid] == r {
			delete(r.gateway.routes, r.uid)
		}
		r.gateway.mu.Unlock()
		if r.conn != nil { // nil: the placeholder of an inherited gateway
			_ = r.conn.Close()
		}
		if r.daemonEnd != nil {
			_ = r.daemonEnd.Close()
		}
	})
	return nil
}

// release closes the route and, when it was the port's last, the shared listener. Called under g.mu.
func (r *gatewayRoute) release() error {
	err := r.Close()
	r.gateway.closeIfUnused()
	return err
}

func (r *gatewayRoute) Accept() (net.Conn, error) {
	return nil, errors.New("gateway route is not a listener")
}
func (r *gatewayRoute) Addr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(splitdns.BrowserGatewayIP), Port: r.gateway.port}
}
func (*gatewayRoute) handedOver() {}

// leaseListenPort is the port the lease's socket really listens on: the free high port its redirect sends the
// lease's own port to (portRedirects).
func leaseListenPort(l *guardedLease) int {
	if route, ok := l.listener.(*gatewayRoute); ok {
		return route.gateway.listenPort()
	}
	if l.listener == nil {
		return l.port
	}
	switch addr := l.listener.Addr().(type) {
	case *net.TCPAddr:
		return addr.Port
	case *net.UDPAddr:
		return addr.Port
	}
	return l.port
}
