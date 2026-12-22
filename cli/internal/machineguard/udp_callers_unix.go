//go:build linux || darwin

package machineguard

import (
	"maps"
	"net"
	"net/netip"
	"os"
	"time"
)

// packetCallers is checkCaller for UDP, which has no connection to check once: every socket on the sender's port must
// be this user's and held in this container. All of them, because a program may send from any local address on its
// port (IP_PKTINFO), not only the one its socket shows. A sender that closed its socket already cannot be told and is
// refused. One goroutine uses it (Serve).
type packetCallers struct {
	to      net.Addr
	sockets func(port uint16) ([]socketOwner, error)
	held    func(inode uint32) bool
	seen    map[netip.AddrPort]packetVerdict
}

type packetVerdict struct {
	allowed bool
	inodes  map[uint32]bool // known to be held here
	at      time.Time
}

const (
	// packetVerdictFor bounds the kernel lookups of a busy sender, and how long another user who takes over a sender's
	// port would pass for it.
	packetVerdictFor = 100 * time.Millisecond
	maxPacketSenders = 4096
)

func (c *packetCallers) allow(client netip.AddrPort) bool {
	last, known := c.seen[client]
	if known && time.Since(last.at) < packetVerdictFor {
		return last.allowed
	}
	uid, inodes, err := c.check(client, last.inodes)
	if err != nil {
		refuseCaller(c.to, uid, err)
	}
	if !known && len(c.seen) >= maxPacketSenders {
		maps.DeleteFunc(c.seen, func(_ netip.AddrPort, v packetVerdict) bool { return time.Since(v.at) >= packetVerdictFor })
		if len(c.seen) >= maxPacketSenders {
			clear(c.seen)
		}
	}
	if c.seen == nil {
		c.seen = map[netip.AddrPort]packetVerdict{}
	}
	c.seen[client] = packetVerdict{allowed: err == nil, inodes: inodes, at: time.Now()}
	return err == nil
}

func (c *packetCallers) check(client netip.AddrPort, held map[uint32]bool) (uint32, map[uint32]bool, error) {
	if !client.Addr().IsLoopback() {
		return 0, nil, errAttributionUnsupported
	}
	owners, err := c.sockets(client.Port())
	if err != nil {
		return 0, nil, err
	}
	if len(owners) == 0 {
		return 0, nil, errAttributionNotFound
	}
	for _, owner := range owners {
		if int(owner.UID) != os.Geteuid() {
			return owner.UID, nil, errAttributionNoDaemon
		}
	}
	inodes := map[uint32]bool{}
	for _, owner := range owners {
		if owner.Inode == 0 || !held[owner.Inode] && !c.held(owner.Inode) {
			return owner.UID, nil, errAttributionElsewhere
		}
		inodes[owner.Inode] = true
	}
	return owners[0].UID, inodes, nil
}
