//go:build linux || darwin

package machineguard

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"sync"
	"time"
)

// A guard without root (user mode: a container run with --user) has no firewall rules, so it checks each caller itself
// before the daemon sees the connection: the kernel names the connecting socket's uid, which must be the daemon's own, and
// a process of this container must hold that socket. The second test keeps out other containers sharing the network
// namespace (a Kubernetes pod), which often run as the same uid. Whoever cannot be told is refused.

// checkedListener puts a machine's or service's listener behind that check, on the gateway's own path (sharedGateway).
func checkedListener(listener net.Listener, uid string, port int) (net.Listener, error) {
	owner, err := strconv.ParseUint(uid, 10, 32)
	if err != nil {
		return nil, errors.Join(errors.New("invalid Unix guard owner"), listener.Close())
	}
	gateway := &sharedGateway{port: port, listener: listener, routes: map[uint32]*gatewayRoute{}, slots: make(chan struct{}, maxGatewayAttributions),
		lookup: platformLookupOwners, release: func(*sharedGateway) {}}
	route, err := gateway.addRoute(uint32(owner))
	if err != nil {
		return nil, errors.Join(err, listener.Close())
	}
	go gateway.serve()
	return route, nil
}

// checkCaller is attributeConnection for a guard without rules: the connecting socket must also be held by a process of
// this container. held answers for one socket inode; it is socketHeldHere outside tests. A client that already
// half-closed is still its user's (attributeLiveOwner).
func checkCaller[D any](accepted net.Conn, lookup lookupOwners, held func(inode uint32) bool, daemons func(uint32) (D, bool)) (uint32, D, error) {
	var none D
	tuple, err := clientTuple(accepted)
	if err != nil {
		return 0, none, err
	}
	var inode uint32
	uid, err := attributeLiveOwner(tuple, func(tuple socketTuple) ([]socketOwner, error) {
		owners, err := lookup(tuple)
		if len(owners) == 1 {
			inode = owners[0].Inode
		}
		return owners, err
	})
	if err != nil {
		return 0, none, err
	}
	daemon, ok := daemons(uid)
	if !ok {
		return uid, none, errAttributionNoDaemon
	}
	if inode == 0 { // the program closed it already
		return uid, none, errAttributionNotFound
	}
	if !held(inode) {
		if owners, err := lookup(tuple); err == nil && (len(owners) == 0 || len(owners) == 1 && owners[0].Inode != inode) {
			return uid, none, errAttributionNotFound // it closed while it was looked for: nobody was turned away
		}
		return uid, none, errAttributionElsewhere
	}
	return uid, daemon, nil
}

// refusedShownFor is how long pb doctor names the last refused caller.
const refusedShownFor = 10 * time.Minute

// callerRefusals logs each kind of refusal (uid and reason) once and keeps the last for RuntimeStatus.Refused.
var callerRefusals struct {
	sync.Mutex
	logged map[string]bool
	last   string
	at     time.Time
}

const maxLoggedRefusals = 64

// refuseCaller counts a refused caller and says who it was and why, in words for a person.
func refuseCaller(accepted net.Conn, uid uint32, cause error) {
	reason := attributionRefusalReason(cause)
	who := fmt.Sprintf("a program of user id %d", uid)
	why := fmt.Sprintf("only programs of user id %d, whom Paperboat runs as, may use its private addresses", os.Geteuid())
	switch reason {
	case refusalNoDaemon:
	case refusalElsewhere:
		why = fmt.Sprintf("it runs in another container that shares this one's network, or with another group than Paperboat's, and the kernel then does not show whose it is; in this container run it as %d:%d (docker exec without -u does)", os.Geteuid(), os.Getegid())
	default:
		who, why = "a program", "the kernel does not say which user it belongs to"
	}
	text := fmt.Sprintf("%s was kept from %s: %s", who, accepted.LocalAddr(), why)
	gatewayRefusals.Lock()
	gatewayRefusals.counts[reason]++
	gatewayRefusals.Unlock()
	if cause == error(errAttributionNotFound) {
		return // a client that hung up by itself
	}
	key := strconv.FormatUint(uint64(uid), 10) + " " + reason
	callerRefusals.Lock()
	callerRefusals.last, callerRefusals.at = text, time.Now()
	log := !callerRefusals.logged[key] && len(callerRefusals.logged) < maxLoggedRefusals
	if log {
		if callerRefusals.logged == nil {
			callerRefusals.logged = map[string]bool{}
		}
		callerRefusals.logged[key] = true
	}
	callerRefusals.Unlock()
	if log {
		slog.Warn("local access refused: "+text, "reason", reason, "error", cause)
	}
}

// lastRefusedCaller is RuntimeStatus.Refused.
func lastRefusedCaller() string {
	callerRefusals.Lock()
	defer callerRefusals.Unlock()
	if time.Since(callerRefusals.at) > refusedShownFor {
		return ""
	}
	return callerRefusals.last
}
