package daemoncmd

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"sync"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/liveconnections"
)

// A connection accepted and closed before any forward started resets its client: each is reported.
var (
	errForwardLimit = errors.New("the forwarded connection limit is reached")
	errRouteClosing = errors.New("the machine listener is closing")
)

func (c *Coordinator) serveRoute(route *guardedRoute) {
	defer safego.Report()
	defer c.wg.Done()
	for {
		local, err := route.listener.Accept()
		if err != nil {
			if route.isDraining() {
				return // a reset closed the listener on purpose; the forwards stay
			}
			// While the daemon closes a route, the guard shuts the shared socket down when the
			// lease is released, so a pending accept ends with EINVAL instead of "closed".
			if route.ctx.Err() == nil || !(coordinatorExpected(err, false) || errors.Is(err, syscall.EINVAL)) {
				c.retireFailedRoute(route, err)
			}
			return
		}
		select {
		case c.connections <- struct{}{}:
		default:
			errorreport.Current().CaptureFailure(route.ctx, "paperboat-daemon", "local_gateway", "listener_accept", "private_access_dial_failed", errForwardLimit)
			c.observe(route.ctx, "delivery", lifecycleCleanup(local.Close()))
			continue
		}
		if !route.startForward() {
			errorreport.Current().CaptureFailure(route.ctx, "paperboat-daemon", "local_gateway", "listener_accept", "private_access_dial_failed", errRouteClosing)
			c.observe(route.ctx, "delivery", lifecycleCleanup(local.Close()))
			<-c.connections
			return
		}
		go func() {
			defer safego.Report()
			defer route.finishForward()
			defer func() { <-c.connections }()
			if route.serviceID != "" {
				c.forwardDial(route.ctx, local, func(ctx context.Context) (net.Conn, error) {
					return c.cfg.DialService(ctx, route.serviceID, uint16(route.port))
				})
				return
			}
			c.forward(route.ctx, local, route.machineID, route.port)
		}()
	}
}

// Withdraw only the failed owning listener. A late failure from an old
// generation cannot erase a replacement or another machine's native readiness.
func (c *Coordinator) retireFailedRoute(route *guardedRoute, cause error) {
	// A failed listener (the guard restarted or withdrew it) stops new connects only: established forwards do
	// not use it and keep running until a snapshot withdraws their machine and port, or Stop.
	failure := coordinatorFailure("local machine listener failed", cause, route.stopAccepting())
	c.snapshotMu.Lock()
	c.mu.Lock()
	removed := false
	for key, current := range c.routes {
		if current == route {
			delete(c.routes, key)
			removed = true
		}
	}
	if removed {
		c.draining = append(c.draining, route)
	}
	c.mu.Unlock()
	if removed {
		if c.rpcBackend != nil {
			status, err := c.rpcBackend.GetStatus(route.ctx)
			if err != nil {
				failure = coordinatorFailure("local machine listener failed", failure, err)
			} else {
				updates := make([]*daemonrpc.PeerUpdate, 0, len(status.Peers))
				urls := make(map[string]map[int32]string, len(status.Peers))
				for _, peer := range status.Peers {
					ports := slices.Clone(peer.ForwardedPorts)
					if peer.PeerId == route.machineID && route.packets == nil {
						ports = slices.DeleteFunc(ports, func(port int32) bool { return int(port) == route.port })
					}
					updates = append(updates, &daemonrpc.PeerUpdate{PeerId: peer.PeerId, Alias: peer.Alias, AssignedIp: peer.AssignedIp, Approved: peer.Approved, Online: peer.Online, ExportedPorts: ports})
					urls[peer.PeerId] = maps.Clone(peer.BrowserUrls)
				}
				c.mu.Lock()
				names := c.machineNamesLocked(updates)
				c.mu.Unlock()
				c.rpcBackend.ApplyPeerSnapshot(updates, status.Generation, urls, names)
			}
		}
		c.reconcileErr = failure
		if c.haveSnapshot { // a restarted guard closed this listener: reconnect now, not at the next guard watch tick
			c.scheduleReconcileRetry(c.lastPeers, c.lastRevision)
		}
	}
	c.snapshotMu.Unlock()
	if removed {
		c.reportReconcileFailure(route.ctx, "listener_accept", failure)
	} else if !coordinatorExpected(failure, false) {
		c.observe(route.ctx, "listener_accept", failure)
	}
}

func (c *Coordinator) forward(ctx context.Context, local net.Conn, machineID string, port int) {
	c.forwardDial(ctx, local, func(ctx context.Context) (net.Conn, error) { return c.cfg.DialMachine(ctx, machineID, port) })
}

// forwardDial copies between local and the stream dial opens, both ways with half-close.
func (c *Coordinator) forwardDial(ctx context.Context, local net.Conn, dial func(context.Context) (net.Conn, error)) {
	var causes []error
	var remote net.Conn
	stage := "target_connect"
	var localOnce, remoteOnce sync.Once
	var localErr, remoteErr error
	// The first failed step owns the report; a reset is a failure here even though cleanup then closes both ends.
	reported := false
	closeLocal := func() { localOnce.Do(func() { localErr = lifecycleCleanup(local.Close()) }) }
	closeRemote := func() {
		if remote != nil {
			remoteOnce.Do(func() { remoteErr = lifecycleCleanup(remote.Close()) })
		}
	}
	defer func() {
		closeLocal()
		closeRemote()
		causes = append(causes, localErr, remoteErr)
		err := coordinatorFailure("local machine stream failed", causes...)
		if stage == "delivery" || ctx.Err() != nil {
			if coordinatorExpected(err, true) {
				return
			}
		}
		if !reported {
			c.observe(ctx, stage, err)
		}
	}()
	var err error
	remote, err = dial(ctx)
	if err != nil {
		causes = append(causes, err)
		if ctx.Err() == nil {
			reported = true
			errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "local_gateway", "peer_connect", errorreport.PrivateAccessCode("dial", err), err)
		}
		return
	}
	defer liveconnections.TrackForward()()
	stage = "delivery"
	done := make(chan error, 2)
	go func() {
		defer safego.Report()
		_, err := io.Copy(remote, local)
		if half, ok := remote.(interface{ CloseWrite() error }); ok {
			err = errors.Join(err, half.CloseWrite())
		}
		done <- err
	}()
	go func() {
		defer safego.Report()
		_, err := io.Copy(local, remote)
		if half, ok := local.(interface{ CloseWrite() error }); ok {
			err = errors.Join(err, half.CloseWrite())
		}
		done <- err
	}()
	canceled := ctx.Done()
	for remaining := 2; remaining > 0; {
		select {
		case copyErr := <-done:
			remaining--
			if copyErr != nil {
				if !reported && canceled != nil && !errors.Is(copyErr, net.ErrClosed) {
					reported = true
					errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "local_gateway", "delivery", errorreport.PrivateAccessCode("copy", copyErr), copyErr)
				}
				causes = append(causes, copyErr)
				closeLocal()
				closeRemote()
			}
		case <-canceled:
			closeLocal()
			closeRemote()
			canceled = nil
		}
	}
}

func (c *Coordinator) stopStarted() error { return c.Stop() }
