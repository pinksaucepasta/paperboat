//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// Gateway attribution (PLAN 3b multi-account hosts, rev 3): the host gateway hands a connection to the daemon of the
// OS user that owns the CONNECTING socket, found from the kernel by the exact tuple. It fails closed: no single live
// owner, or an owner without a registered daemon, refuses the connection. It never uses the accepted socket's owner,
// a hostname, a cached tuple or "the active user".

// ErrAttribution is the class of every attribution refusal; callers branch on the typed causes below.
var ErrAttribution = errors.New("gateway connection owner could not be attributed")

type attributionError struct{ reason string }

func (e attributionError) Error() string      { return "gateway attribution: " + e.reason }
func (attributionError) Is(target error) bool { return target == ErrAttribution }

var (
	errAttributionNotFound     = attributionError{"no live connecting socket for the connection"}
	errAttributionAmbiguous    = attributionError{"more than one connecting socket matches the connection"}
	errAttributionInconsistent = attributionError{"the kernel answered for a different connection"}
	errAttributionUnsupported  = attributionError{"only loopback TCP connections are attributed"}
	errAttributionElsewhere    = attributionError{"no process of this container that this user may look at holds the connecting socket"}
	errAttributionNoDaemon     = attributionError{"the connecting OS user has no Paperboat daemon on this computer"}
)

// redirectListenIP is the one address the guard puts on lo0 on macOS: every lease's socket listens there on its own port,
// and PF sends the lease's address and port to it. No name points to it, and it is not the gateway's own address: while
// another program has PF flushed, an address on lo0 reaches whatever listens on every address.
const redirectListenIP = "127.100.0.2"

const (
	attributionAttempts = 3
	attributionBudget   = 50 * time.Millisecond
)

// socketTuple is the connecting (client) socket: Source is the client's address, Destination the gateway's.
type socketTuple struct {
	Source, Destination netip.AddrPort
}

// socketOwner is one kernel answer for a tuple.
type socketOwner struct {
	Tuple       socketTuple
	UID         uint32
	Established bool
	// Live is a socket that still names its user: established or half-closed, not TIME_WAIT/CLOSED (which report
	// uid 0). A client that wrote and half-closed before the proxy looked is Live but no longer Established.
	Live bool
	// Inode names the socket in /proc/<pid>/fd (Linux only): which process holds it (checkCaller).
	Inode uint32
}

// lookupOwners asks the kernel which sockets have tuple. It returns every match.
type lookupOwners func(socketTuple) ([]socketOwner, error)

// clientTuple is the connecting socket's tuple of a connection the gateway accepted: the reverse of the accepted one.
func clientTuple(accepted net.Conn) (socketTuple, error) {
	local, lok := accepted.LocalAddr().(*net.TCPAddr)
	remote, rok := accepted.RemoteAddr().(*net.TCPAddr)
	if !lok || !rok {
		return socketTuple{}, errAttributionUnsupported
	}
	tuple := socketTuple{Source: remote.AddrPort(), Destination: local.AddrPort()}
	tuple.Source = netip.AddrPortFrom(tuple.Source.Addr().Unmap(), tuple.Source.Port())
	tuple.Destination = netip.AddrPortFrom(tuple.Destination.Addr().Unmap(), tuple.Destination.Port())
	if !tuple.Source.Addr().IsLoopback() || !tuple.Destination.Addr().IsLoopback() {
		return socketTuple{}, errAttributionUnsupported
	}
	return tuple, nil
}

// attributeOwner returns the uid of the single live connecting socket of tuple. A missing answer is retried, at most
// attributionAttempts times within attributionBudget; an ambiguous, inconsistent or not established answer is refused
// at once.
func attributeOwner(tuple socketTuple, lookup lookupOwners) (uint32, error) {
	return attributeOwnerState(tuple, lookup, false)
}

// attributeLiveOwner is attributeOwner for a caller that serves a client which may already have sent its request and
// half-closed (a loopback proxy): the owner of a half-closed socket is still its user.
func attributeLiveOwner(tuple socketTuple, lookup lookupOwners) (uint32, error) {
	return attributeOwnerState(tuple, lookup, true)
}

// attributeAccepted is attributeOwnerState for an accepted connection.
func attributeAccepted(accepted net.Conn, tuple socketTuple, lookup lookupOwners, live bool) (uint32, error) {
	uid, err := attributeOwnerState(tuple, lookup, live)
	return ownerOfOpen(accepted, uid, err)
}

// ownerOfOpen keeps the answer of a lookup only if accepted is still open after it. The kernel names a socket by its
// ports, and a client that resets frees its port at once: another user's program that connects from it next would vouch for
// the dead connection, whose bytes are still readable. While the accepted end is open nobody else can hold the tuple.
func ownerOfOpen(accepted net.Conn, uid uint32, err error) (uint32, error) {
	if err == nil {
		err = stillOpen(accepted)
	}
	if err != nil {
		return 0, err
	}
	return uid, nil
}

// stillOpen is nil while the kernel keeps accepted's connection; one it reset or dropped, or cannot be asked about, is refused.
func stillOpen(accepted net.Conn) error {
	conn, ok := accepted.(syscall.Conn)
	if !ok {
		return errAttributionUnsupported
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return errors.Join(errAttributionNotFound, err)
	}
	var open bool
	var stateErr error
	if err := errors.Join(raw.Control(func(fd uintptr) { open, stateErr = socketOpen(fd) }), stateErr); err != nil {
		return errors.Join(errAttributionNotFound, err)
	}
	if !open {
		return errAttributionNotFound
	}
	return nil
}

func attributeOwnerState(tuple socketTuple, lookup lookupOwners, live bool) (uint32, error) {
	deadline := time.Now().Add(attributionBudget)
	err := error(errAttributionNotFound)
	for attempt := 0; attempt < attributionAttempts; attempt++ {
		if attempt > 0 {
			wait := time.Until(deadline) / time.Duration(attributionAttempts-attempt)
			if wait <= 0 {
				break
			}
			//paperboat:allow-source-policy sleep owner=machineguard reason=bounded-kernel-attribution-retry
			time.Sleep(wait)
		}
		owners, lookupErr := lookup(tuple)
		switch {
		case lookupErr != nil:
			err = errors.Join(errAttributionNotFound, lookupErr)
			continue
		case len(owners) == 0:
			err = errAttributionNotFound
			continue
		case len(owners) > 1:
			return 0, errAttributionAmbiguous
		case owners[0].Tuple != tuple:
			return 0, errAttributionInconsistent
		case !owners[0].Established && !(live && owners[0].Live):
			// A closing or TIME_WAIT socket no longer names its user (time-wait sockets report uid 0).
			return 0, errAttributionNotFound
		}
		return owners[0].UID, nil
	}
	return 0, err
}

// attributeConnection finds the daemon an accepted gateway connection belongs to. daemons maps a uid to its
// registered daemon; a uid without one (root, system users, users who never installed) is refused with
// errAttributionNoDaemon, which the gateway answers with the refusal page on 80 and a close elsewhere (443 too:
// no per-user CA exists for such a caller, so no certificate it trusts). port is the port the client dialed when
// the gateway listens elsewhere (0: the accepted connection's own).
func attributeConnection[D any](accepted net.Conn, port uint16, lookup lookupOwners, daemons func(uint32) (D, bool)) (uint32, D, error) {
	var none D
	tuple, err := clientTuple(accepted)
	if err != nil {
		return 0, none, err
	}
	if port != 0 { // a redirected gateway port: the client socket still names what it dialed
		dialed := tuple.Destination.Addr()
		if dialed.String() == redirectListenIP {
			dialed = netip.MustParseAddr(splitdns.BrowserGatewayIP)
		}
		tuple.Destination = netip.AddrPortFrom(dialed, port)
	}
	uid, err := attributeAccepted(accepted, tuple, lookup, false)
	if err != nil {
		return 0, none, err
	}
	daemon, ok := daemons(uid)
	if !ok {
		return uid, none, errAttributionNoDaemon
	}
	return uid, daemon, nil
}
