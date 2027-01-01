//go:build linux

package appcore

import (
	"cmp"
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"
)

// While an exit node is selected the VPN also takes everything public, and every app's connections leave through that
// machine. Names are resolved there too: the device's DNS answers a public name with a stand-in address
// (198.18.0.0/15) and the connection to it asks the exit node for the name, so neither the network the device is on
// nor a third resolver sees it. UDP goes the same way (udp.go), except DNS, which the device answers. While the
// exit node is offline or withdrawn its traffic is refused, never sent directly. The device's own network stays direct.

const maxExitFlows = 512

// directRanges never go through the exit node: this network, private, special-purpose and multicast ranges.
var directRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("224.0.0.0/3"),
}

// nat64 is how a network without IPv4 writes an IPv4 address (RFC 6052): public, so it goes through the exit node too.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

// vpnRoutes are the TUN's routes: the machines' range, and with an exit node every public address too.
func vpnRoutes(exit bool) []string {
	routes := []string{vpnPrefix.String()}
	if !exit {
		return routes
	}
	var public func(netip.Prefix)
	public = func(p netip.Prefix) {
		inside := func(d netip.Prefix) bool { return d.Bits() <= p.Bits() && d.Contains(p.Addr()) }
		switch {
		case slices.ContainsFunc(directRanges, inside):
		case slices.ContainsFunc(directRanges, p.Overlaps):
			low := netip.PrefixFrom(p.Addr(), p.Bits()+1)
			high := p.Addr().As4()
			high[p.Bits()/8] |= 0x80 >> (p.Bits() % 8)
			public(low)
			public(netip.PrefixFrom(netip.AddrFrom4(high), p.Bits()+1))
		default:
			routes = append(routes, p.String())
		}
	}
	public(netip.MustParsePrefix("0.0.0.0/0"))
	return append(routes, "2000::/3", nat64.String())
}

func (c *Core) exitPath() string { return exitnode.Path(slotDir(c.dataDir, c.slot)) }

// exitStatus evaluates the selection against the last listing.
func (c *Core) exitStatus() exitnode.Status {
	selection, selected, err := exitnode.Load(c.exitPath())
	machines := c.inventory.exitMachines()
	index := slices.IndexFunc(machines, func(m exitMachine) bool {
		return m.ID == selection.MachineID && slices.Contains(m.workspaces, selection.Workspace)
	})
	return exitnode.Evaluate(selection, selected || err != nil, index >= 0, index >= 0 && machines[index].Online)
}

// exitSelected is the selected exit node as the app shows it, nil when there is none.
func (c *Core) exitSelected() map[string]any {
	status := c.exitStatus()
	if status.State == exitnode.Off {
		return nil
	}
	return map[string]any{"id": status.MachineID, "alias": status.Machine, "state": string(status.State)}
}

type exitMachine struct {
	ID     string `json:"id"`
	Alias  string `json:"alias"`
	Online bool   `json:"online"`

	workspaces []string // that offer it
}

// offeredHere are the machines the selected workspace offers as an exit node.
func (c *Core) offeredHere(here workspace) []exitMachine {
	return slices.DeleteFunc(c.inventory.exitMachines(), func(m exitMachine) bool { return !slices.Contains(m.workspaces, here.ID) })
}

// exitMachines are the machines the person may use as an exit node, in any workspace.
func (i *inventory) exitMachines() []exitMachine {
	i.mu.RLock()
	defer i.mu.RUnlock()
	out := []exitMachine{}
	for _, m := range i.machines {
		for _, service := range i.services {
			if service.MachineID == m.ID && service.ExitNode {
				out = append(out, exitMachine{m.ID, m.Alias, m.Online, service.ExitWorkspaces})
			}
		}
	}
	slices.SortFunc(out, func(a, b exitMachine) int { return cmp.Compare(strings.ToLower(a.Alias), strings.ToLower(b.Alias)) })
	return out
}

func (c *Core) exitList(arguments) (any, error) {
	if _, _, err := c.refreshInventory(c.lifetime); err != nil {
		return nil, err
	}
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	here, _ := s.selected()
	out := map[string]any{"machines": c.offeredHere(here)}
	if selected := c.exitSelected(); selected != nil {
		out["selected"] = selected
	}
	return out, nil
}

// exitSet selects an exit node, or none (""). The running VPN takes the new routes (the "exit" event).
func (c *Core) exitSet(a arguments) (any, error) {
	s, err := c.currentSession()
	if err != nil {
		return nil, err
	}
	id := a.str("machineId")
	if id == "" {
		if _, err := exitnode.Clear(c.exitPath()); err != nil {
			return nil, failure("vpn", "Paperboat could not turn the exit node off. Try again.", err)
		}
	} else {
		here, _ := s.selected()
		machines := c.offeredHere(here)
		index := slices.IndexFunc(machines, func(m exitMachine) bool { return m.ID == id })
		if index < 0 {
			return nil, failure("not_found", "This machine is not offered to you as an exit node any more.", nil)
		}
		if err := exitnode.Save(c.exitPath(), exitnode.Selection{MachineID: id, Alias: machines[index].Alias, Workspace: here.ID, SelectedAt: time.Now().UTC()}); err != nil {
			return nil, failure("vpn", "Paperboat could not save the exit node. Try again.", err)
		}
	}
	c.emit("exit", map[string]any{})
	c.exitChanged()
	return c.vpnState(), nil
}

// exitChanged tells the app when the exit node's state moved: chosen, offline, withdrawn, or back.
func (c *Core) exitChanged() {
	state := string(c.exitStatus().State)
	c.mu.Lock()
	changed := c.exitState != state
	c.exitState = state
	c.mu.Unlock()
	if changed {
		c.emit("vpn", c.vpnState())
	}
}

func (c *Core) vpnRoutes(arguments) (any, error) {
	return map[string]any{"routes": vpnRoutes(c.exitStatus().State != exitnode.Off)}, nil
}

// exitNames gives public names stand-in addresses, the oldest reused first once maxExitNames are out.
type exitNames struct {
	mu     sync.Mutex
	byName map[string]int
	names  []string
	next   int
}

const maxExitNames = 1 << 16

var exitNamePrefix = netip.MustParsePrefix("198.18.0.0/15")

func exitNameAddress(slot int) netip.Addr {
	slot++ // never the network's own address
	return netip.AddrFrom4([4]byte{198, 18 + byte(slot>>16), byte(slot >> 8), byte(slot)})
}

func (e *exitNames) address(name string) netip.Addr {
	e.mu.Lock()
	defer e.mu.Unlock()
	if slot, ok := e.byName[name]; ok {
		return exitNameAddress(slot)
	}
	if e.byName == nil {
		e.byName = map[string]int{}
	}
	slot := e.next
	if e.next = (e.next + 1) % maxExitNames; slot == len(e.names) {
		e.names = append(e.names, name)
	} else {
		delete(e.byName, e.names[slot])
		e.names[slot] = name
	}
	e.byName[name] = slot
	return exitNameAddress(slot)
}

func (e *exitNames) name(addr netip.Addr) (string, bool) {
	b := addr.As4()
	slot := int(b[1]-18)<<16 | int(b[2])<<8 | int(b[3])
	e.mu.Lock()
	defer e.mu.Unlock()
	if slot--; slot < 0 || slot >= len(e.names) {
		return "", false
	}
	return e.names[slot], true
}

// exitTakes says whether a name goes through the selected exit node: every name but this network's own. carried is
// false for one the exit node cannot be asked for (_service names): it is answered as empty, never asked here.
func (g *gateway) exitTakes(name string) (takes, carried bool) {
	return g.routes().ExitRoutes(name), nativeprivate.HostName(name)
}

// exitFailed reads the machines again when the exit node itself did not carry a connection, at most once per
// inventoryRefresh: with the app in the background nothing else tells that it went offline or came back.
func (v *vpnStack) exitFailed(err error) {
	if errors.Is(err, lanroute.ErrNotAnswering) || !v.dns.refreshDue() { // the site's fault, through a working exit node
		return
	}
	ctx, cancel := context.WithTimeout(v.ctx, listingWait)
	defer cancel()
	_ = v.listing.refresh(ctx) // the next failed connection asks again
}

// acceptExit carries a connection to a public address through the exit node. As for a machine's port, it is opened
// before the app's handshake completes, so a refusal reaches the app at once.
func (v *vpnStack) acceptExit(r *tcp.ForwarderRequest, dst netip.Addr, port uint16) {
	host, known := lanaddr.Reached(dst).String(), true
	if exitNamePrefix.Contains(dst) {
		host, known = v.exitNames.name(dst)
	}
	if !known || !acquire(v.exitFlows) {
		r.Complete(true)
		return
	}
	release := func() { <-v.exitFlows }
	v.wg.Add(1)
	defer v.wg.Done()
	remote, err := v.gateway.dialExit(v.ctx, host, port)
	if err != nil {
		release()
		r.Complete(true)
		v.exitFailed(err)
		return
	}
	var wq waiter.Queue
	ep, tcpErr := r.CreateEndpoint(&wq)
	if tcpErr != nil {
		_ = remote.Close()
		release()
		r.Complete(true)
		return
	}
	r.Complete(false)
	ep.SocketOptions().SetKeepAlive(true)
	conn := gonet.NewTCPConn(&wq, ep)
	v.wg.Add(1)
	go func() {
		defer v.wg.Done()
		defer release()
		defer conn.Close()
		defer remote.Close()
		bridge(v.ctx, conn, remote)
	}()
}
