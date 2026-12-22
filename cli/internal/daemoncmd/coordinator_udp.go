package daemoncmd

import (
	"context"
	"net/netip"

	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
	"github.com/pinksaucepasta/paperboat/cli/internal/udplink"
)

// acquireRoute gets route's listener from the guard, for one port of the claim's machine or published host.
func (c *Coordinator) acquireRoute(ctx context.Context, nameClient guardedNameClient, route *guardedRoute, claim, hostname string, preferred netip.Addr, udp bool) (err error) {
	if udp {
		route.packets, route.address, err = nameClient.AcquireMachineUDP(ctx, c.cfg.AccountID, claim, hostname, preferred, route.port)
	} else {
		route.listener, route.address, err = nameClient.AcquireMachine(ctx, c.cfg.AccountID, claim, hostname, preferred, route.port)
	}
	if err == nil {
		route.ctx, route.cancel = context.WithCancel(c.ctx)
	}
	return err
}

// startRoute serves an acquired route. c.mu held.
func (c *Coordinator) startRoute(key string, route *guardedRoute) {
	c.routes[key] = route
	c.wg.Add(1)
	if route.packets != nil {
		go c.servePackets(route)
	} else {
		go c.serveRoute(route)
	}
}

// servePackets carries a UDP port's packets on one link. A reset closes it with its listener: the next listener's link
// reaches the same sockets on the other machine, so a client's flow goes on.
func (c *Coordinator) servePackets(route *guardedRoute) {
	defer safego.Report()
	defer c.wg.Done()
	link := udplink.New(route.ctx, func(ctx context.Context, handler udpflow.Handler) (udplink.Packets, error) {
		packets, err := c.openPackets(ctx, route, handler)
		if err != nil {
			return nil, err
		}
		ended := liveconnections.TrackForward()
		go func() { <-packets.Done(); ended() }()
		return packets, nil
	}, route.packets.Send, func(err error) {
		errorreport.Current().CaptureFailure(route.ctx, "paperboat-daemon", "local_gateway", "peer_connect", errorreport.PrivateAccessCode("dial", err), err)
	})
	defer link.Close()
	err := route.packets.Serve(link.Send)
	if route.isDraining() || route.ctx.Err() != nil {
		return
	}
	c.retireFailedRoute(route, err)
}

func (c *Coordinator) openPackets(ctx context.Context, route *guardedRoute, handler udpflow.Handler) (udplink.Packets, error) {
	if route.serviceID != "" {
		return c.cfg.OpenServicePackets(ctx, route.serviceID, uint16(route.port), handler)
	}
	return c.cfg.OpenMachinePackets(ctx, route.machineID, route.port, handler)
}
