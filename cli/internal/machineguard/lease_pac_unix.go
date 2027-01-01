//go:build linux || darwin

package machineguard

import (
	"context"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// serveLeasePAC serves the PAC endpoint.
func (g *guardServer) serveLeasePAC() (*http.Server, error) {
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(LeasePACPort)))
	if err != nil {
		return nil, err
	}
	owner := func(r *http.Request) (uint32, error) {
		conn, _ := r.Context().Value(leaseConnKey{}).(net.Conn)
		if conn == nil {
			return 0, errAttributionNotFound
		}
		tuple, err := clientTuple(conn)
		if err != nil {
			return 0, err
		}
		return attributeOwner(tuple, platformLookupOwners)
	}
	server := &http.Server{
		Handler: httpaccess.Wrap(httpaccess.Options{Server: "tunnel_pac", FailuresOnly: true}, g.switchReaders(owner, g.leasePACHandler(owner))),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, leaseConnKey{}, c)
		},
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       10 * time.Second,
	}
	go func() {
		defer safego.Report()
		_ = server.Serve(listener)
	}()
	return server, nil
}

type leaseConnKey struct{}

// switchReaders is next, and the switch of the program that read the PAC while its connection is still open.
func (g *guardServer) switchReaders(owner func(*http.Request) (uint32, error), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		armed := g.armed()
		if len(armed) == 0 {
			return
		}
		reader, err := owner(r)
		if err != nil {
			return
		}
		if reader == 0 && g.switchSystem() {
			return
		}
		uid := strconv.FormatUint(uint64(reader), 10)
		due, ok := armed[uid]
		client, clientErr := netip.ParseAddrPort(r.RemoteAddr)
		server := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), LeasePACPort)
		if !ok || clientErr != nil {
			return
		}
		_ = EndDirect(uid, client, server, due.keep) // notes its failure
	})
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
