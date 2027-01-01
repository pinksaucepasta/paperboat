//go:build darwin

package machineguard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const leaseProxyJournal = "system-proxy.json"

func leaseProxyManager(stateDir string, runner privateproxyconfig.CommandRunner) (*privateproxyconfig.Manager, error) {
	return privateproxyconfig.New(filepath.Join(stateDir, leaseProxyJournal), privateproxyconfig.NewMacOSAdapter(runner))
}

// startLeasePAC serves the PAC endpoint and points the system auto-proxy at it while a user has a PAC. A failure is not fatal: machine
// names keep working, private temporary tunnels stay unrouted. The setting survives a guard restart.
func (g *guardServer) startLeasePAC(ctx context.Context) func() {
	server, err := g.serveLeasePAC()
	if err != nil {
		fmt.Fprintf(os.Stderr, "private temporary tunnel PAC endpoint unavailable: %v\n", err)
		return func() {}
	}
	stopProxy, err := g.startSystemProxy()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Safari and other programs on the system's networking do not use private tunnels and the exit node: %v\n", err)
		stopProxy = func() {}
	}
	manager, err := leaseProxyManager(g.cfg.StateDir, privateproxyconfig.ExecRunner{})
	if err == nil {
		err = manager.Recover(ctx)
	}
	installed := false
	// set points the system at the guard's PAC while a user has one, and puts the setting from before back otherwise.
	set := func(ctx context.Context) error {
		g.mu.Lock()
		needed := len(g.pacUsers()) > 0
		g.mu.Unlock()
		if needed && installed {
			return manager.Refresh(ctx, newLeasePACURL())
		}
		change := manager.Remove
		if needed {
			change = func(ctx context.Context) error { return manager.Install(ctx, newLeasePACURL()) }
		}
		err := change(ctx)
		if err == nil {
			installed = needed
		}
		return err
	}
	if err == nil {
		err = set(ctx)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "private temporary tunnel system proxy not set: %v\n", err)
		return func() { stopProxy(); _ = server.Close() }
	}
	g.pacChanged = make(chan struct{}, 1) // no daemon is connected yet
	announceCtx, cancel := context.WithCancel(ctx)
	announced := make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(announced)
		g.announceLeasePAC(announceCtx, leasePACSettle, set)
	}()
	return func() {
		cancel()
		<-announced // the next guard, or an uninstall, reads the journal
		g.mu.Lock()
		needed := len(g.pacUsers()) > 0
		g.mu.Unlock()
		if installed && !needed { // withdrawn a moment ago. A restart or an update keeps browsers on the exit node
			last, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer done()
			if err := manager.Remove(last); err != nil {
				fmt.Fprintf(os.Stderr, "the system proxy setting from before was not put back: %v\n", err)
			}
		}
		stopProxy()
		_ = server.Close()
	}
}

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

// loginUser: every user has their own hostd's PAC here, and the setting is for the whole Mac.
func (g *guardServer) loginUser(string) bool { return true }
