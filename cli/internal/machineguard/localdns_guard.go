//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// localDNS is the guard's DNS server for the local access domains on machineloopback.LocalDNS and the OS split DNS
// that sends the default domain to it. The server answers from the zone publishDNS hands it; the OS configuration
// follows the default domain. Both stay in place across a guard stop (a restart or update is seconds), and pb
// uninstall removes the configuration (Purge).
type localDNS struct {
	server   localdns.Server
	resolver localdns.ResolverConfig
	domain   chan string   // the default domain to configure; the newest wins
	tried    chan struct{} // closed after the first configuration attempt (macOS: it adds the lo0 alias serve binds)

	mu            sync.Mutex
	serveFailure  string // why names do not resolve here, for RuntimeStatus.LocalDNS
	configFailure string
	applied       string
}

// newResolverConfig is the OS split-DNS configuration; tests replace it.
var newResolverConfig = localdns.NewResolverConfig

// localDNSRetry is how long a failed bind or OS configuration waits before the next attempt.
var localDNSRetry = 30 * time.Second

// startLocalDNS starts serving and configuring; the returned function stops serving and waits.
func (g *guardServer) startLocalDNS(ctx context.Context) func() {
	dns := &localDNS{resolver: newResolverConfig(g.cfg.StateDir), domain: make(chan string, 1), tried: make(chan struct{})}
	g.mu.Lock()
	g.dns = dns
	g.publishDNS()
	g.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer safego.Report(); defer wg.Done(); dns.serve(ctx) }()
	go func() { defer safego.Report(); defer wg.Done(); dns.configure(ctx) }()
	return func() { cancel(); wg.Wait() }
}

// publishDNS hands the server the current names and the configuration the default domain. Registry lock held.
func (g *guardServer) publishDNS() {
	if g.dns == nil {
		return
	}
	zone, defaultDomain := g.dnsZone()
	g.dns.server.Update(zone)
	if defaultDomain != "" {
		select {
		case <-g.dns.domain: // replace a pending older domain
		default:
		}
		g.dns.domain <- defaultDomain
	}
}

func (d *localDNS) state() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.serveFailure != "" {
		return d.serveFailure
	}
	return d.configFailure
}

func failureText(step string, err error) string {
	if err == nil {
		return ""
	}
	return step + ": " + err.Error()
}

// serve binds machineloopback.LocalDNS (UDP and TCP) and answers until ctx ends, binding again after a failure.
func (d *localDNS) serve(ctx context.Context) {
	address := machineloopback.LocalDNS.String()
	select {
	case <-ctx.Done():
		return
	case <-d.tried:
	case <-time.After(5 * time.Second): // no domain yet: serve anyway, the zone refuses everything until one exists
	}
	for ctx.Err() == nil {
		var lc net.ListenConfig
		udp, err := lc.ListenPacket(ctx, "udp4", address)
		var tcp net.Listener
		if err == nil {
			if tcp, err = lc.Listen(ctx, "tcp4", address); err != nil {
				udp.Close()
			}
		}
		if err == nil {
			d.mu.Lock()
			d.serveFailure = ""
			d.mu.Unlock()
			err = d.server.Serve(ctx, udp, tcp)
		}
		if ctx.Err() != nil {
			return
		}
		d.mu.Lock()
		d.serveFailure = failureText("serve local DNS on "+address, err)
		d.mu.Unlock()
		slog.Warn("local DNS for published service names is unavailable; retrying", "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(localDNSRetry):
		}
	}
}

// configure points the OS split DNS of the default domain at the server, again when the domain changes and after
// a failure (a systemd-resolved restart, a file another program removed are repaired at the next domain signal).
func (d *localDNS) configure(ctx context.Context) {
	var retry <-chan time.Time
	domain := ""
	for {
		select {
		case <-ctx.Done():
			return
		case domain = <-d.domain:
			d.mu.Lock()
			unchanged := domain == d.applied // a failed Apply is retried by its timer, not by every publish
			d.mu.Unlock()
			if unchanged {
				continue
			}
		case <-retry:
		}
		retry = nil
		if domain == "" {
			continue
		}
		applyCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		err := d.resolver.Apply(applyCtx, domain, machineloopback.LocalDNS.Addr())
		cancel()
		d.mu.Lock()
		d.applied, d.configFailure = domain, failureText(fmt.Sprintf("send %s to the local DNS server", domain), err)
		d.mu.Unlock()
		select {
		case <-d.tried:
		default:
			close(d.tried)
		}
		if err != nil && !errors.Is(err, localdns.ErrResolverUnsupported) && ctx.Err() == nil {
			slog.Warn("local DNS configuration failed; retrying", "domain", domain, "error", err)
			retry = time.After(localDNSRetry)
		}
	}
}

// removeResolverConfig withdraws the OS split DNS the guard configured (pb uninstall).
func removeResolverConfig(ctx context.Context, stateDir string) error {
	if err := newResolverConfig(stateDir).Remove(ctx); err != nil {
		return fmt.Errorf("remove the local DNS configuration: %w", err)
	}
	return nil
}
