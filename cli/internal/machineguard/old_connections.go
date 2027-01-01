//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// Turning an exit node on switches a browser that is open at once: the program that reads the new PAC connects through the
// exit node from then on, and EndDirect ends what it still has open straight to the internet, so that it starts again on
// the new way. Every other program keeps its connections: one that never reads the PAC does not follow the exit node.

// switchDelay is between a program reading the PAC and the end of its older connections: it has taken the new way by then.
const switchDelay = time.Second

// maxKeptNetworks bounds the networks a request names as not to be touched.
const maxKeptNetworks = 256

var (
	errOtherUsersProgram = errors.New("the program that read the PAC is not this user's")
	errTooManyKept       = errors.New("too many networks to keep")
)

// programRun is one run of a program: its pid is given to another once it is gone.
type programRun struct {
	pid     uint32
	started uint64
}

// openConnection is one connection of a program, with what this system needs to end it.
type openConnection struct {
	socketTuple
	udp bool
	id  []byte // Linux: inet_diag_sockid
	// macOS, TCP: the next byte the connection expects, and the one after the last it sent
	seq, ack  uint32
	inProgram bool // macOS: a flow
}

var switching struct {
	sync.Mutex
	runs map[programRun]bool
}

// EndDirect ends, after switchDelay, the connections straight to the internet of uid's program at the client end of reader,
// a connection it reads the PAC on. keep are networks that stay direct. A program is switched once at a time.
func EndDirect(uid string, client, server netip.AddrPort, keep []netip.Prefix) error {
	if len(keep) > maxKeptNetworks {
		return errTooManyKept
	}
	run, err := programAt(uid, socketTuple{Source: client, Destination: server})
	if err != nil {
		noteStillDirect(uid, err)
		return err
	}
	endDirectSoon(uid, run, keep)
	return nil
}

// endDirectSoon is EndDirect for a program that is known.
func endDirectSoon(uid string, run programRun, keep []netip.Prefix) {
	switching.Lock()
	defer switching.Unlock()
	if switching.runs[run] {
		return
	}
	if switching.runs == nil {
		switching.runs = map[programRun]bool{}
	}
	switching.runs[run] = true
	time.AfterFunc(switchDelay, func() {
		defer safego.Report()
		switching.Lock()
		delete(switching.runs, run)
		switching.Unlock()
		open, err := connectionsOf(run)
		noteStillDirect(uid, endListed(open, err, keep, func(open []openConnection) error { return endConnections(run, open) }))
	})
}

// endListed ends what of open the exit node would carry, also when failed says that open is not all of it. Without a list
// nothing is ended: the program may be gone, and its pid another's.
func endListed(open []openConnection, failed error, keep []netip.Prefix, end func([]openConnection) error) error {
	if failed != nil && len(open) == 0 {
		return failed
	}
	return errors.Join(failed, end(slices.DeleteFunc(open, func(c openConnection) bool { return !c.direct(keep) })))
}

// stillDirect is when a switch of each user's programs last failed (RuntimeStatus.StillDirect).
var stillDirect struct {
	sync.Mutex
	at map[string]time.Time
}

// stillDirectShownFor is how long pb exit says that a connection may still be direct.
const stillDirectShownFor = 10 * time.Minute

// noteStillDirect records a switch that left connections open; a program that is gone, or is not uid's, left none.
func noteStillDirect(uid string, err error) {
	if err == nil || errors.Is(err, errOtherUsersProgram) || errors.Is(err, errAttributionNotFound) {
		return
	}
	fmt.Fprintf(os.Stderr, "connections a program had open before the exit node was turned on may stay direct until it closes them: %v\n", err)
	stillDirect.Lock()
	defer stillDirect.Unlock()
	if stillDirect.at == nil {
		stillDirect.at = map[string]time.Time{}
	}
	stillDirect.at[uid] = time.Now()
}

func mayBeDirect(uid string) bool {
	stillDirect.Lock()
	defer stillDirect.Unlock()
	at, ok := stillDirect.at[uid]
	return ok && time.Since(at) < stillDirectShownFor
}

// direct reports whether the exit node would carry c now: TCP, or HTTP/3, to a public address outside keep.
func (c openConnection) direct(keep []netip.Prefix) bool {
	to := c.Destination.Addr().Unmap()
	_, private := lanaddr.PublicOnly(to)
	return !private && (!c.udp || c.Destination.Port() == 443) && !slices.ContainsFunc(keep, func(p netip.Prefix) bool { return p.Contains(to) })
}
