//go:build darwin

package machineguard

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const leaseProxyJournal = "system-proxy.json"

func leaseProxyManager(stateDir string, runner privateproxyconfig.CommandRunner) (*privateproxyconfig.Manager, error) {
	return privateproxyconfig.New(filepath.Join(stateDir, leaseProxyJournal), privateproxyconfig.NewMacOSAdapter(runner))
}

// startLeasePAC serves the PAC endpoint and points the system auto-proxy at it. A failure is not fatal: machine
// names keep working, private temporary tunnels stay unrouted. The setting survives a guard restart; purge restores it.
func (g *guardServer) startLeasePAC(ctx context.Context) func() {
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(LeasePACPort)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "private temporary tunnel PAC endpoint unavailable: %v\n", err)
		return func() {}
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
		Handler: httpaccess.Wrap(httpaccess.Options{Server: "tunnel_pac", FailuresOnly: true}, g.leasePACHandler(owner)),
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
	manager, err := leaseProxyManager(g.cfg.StateDir, privateproxyconfig.ExecRunner{})
	if err == nil {
		err = manager.Recover(ctx)
	}
	if err == nil {
		err = manager.Install(ctx, newLeasePACURL())
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "private temporary tunnel system proxy not set: %v\n", err)
		return func() { _ = server.Close() }
	}
	g.pacChanged = make(chan struct{}, 1) // no daemon is connected yet
	announceCtx, cancel := context.WithCancel(ctx)
	announced := make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(announced)
		g.announceLeasePAC(announceCtx, leasePACSettle, func(ctx context.Context) error { return manager.Refresh(ctx, newLeasePACURL()) })
	}()
	return func() {
		cancel()
		<-announced // the next guard, or an uninstall, reads the journal
		_ = server.Close()
	}
}

type leaseConnKey struct{}

// removeLeaseProxy restores the system auto-proxy setting from before Paperboat set it.
func removeLeaseProxy(ctx context.Context, stateDir string) error {
	return removeLeaseProxyWith(ctx, stateDir, privateproxyconfig.ExecRunner{})
}

func removeLeaseProxyWith(ctx context.Context, stateDir string, runner privateproxyconfig.CommandRunner) error {
	manager, err := leaseProxyManager(stateDir, runner)
	if err != nil {
		return err
	}
	if err := manager.Remove(ctx); err != nil {
		return fmt.Errorf("restore the system auto-proxy setting: %w", err)
	}
	return nil
}

// leaseProxyLeftover reports a system proxy journal purge did not clear.
func leaseProxyLeftover(stateDir string) error {
	if _, err := os.Stat(filepath.Join(stateDir, leaseProxyJournal)); err == nil {
		return fmt.Errorf("the system auto-proxy setting was not restored (%s)", leaseProxyJournal)
	}
	return nil
}
