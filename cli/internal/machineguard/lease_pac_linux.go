package machineguard

import (
	"context"
	"fmt"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// startLeasePAC serves the PAC endpoint and points the Chrome-family browsers at it while a user has a PAC: a user whose
// desktop has no proxy setting those read. A failure is not fatal. A container has no browsers of its own.
func (g *guardServer) startLeasePAC(ctx context.Context) func() {
	if g.cfg.Container || os.Geteuid() != 0 {
		return func() {}
	}
	server, err := g.serveLeasePAC()
	if err != nil {
		fmt.Fprintf(os.Stderr, "browsers on a desktop without a proxy setting do not use the exit node: %v\n", err)
		return func() {}
	}
	set := func(context.Context) error {
		g.mu.Lock()
		needed := len(g.pacUsers()) > 0
		g.mu.Unlock()
		if needed {
			return privateproxyconfig.SetBrowserPolicy(newLeasePACURL())
		}
		return privateproxyconfig.RemoveBrowserPolicy()
	}
	if err := set(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "browser policy of the exit node not set: %v\n", err)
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
		<-announced
		g.mu.Lock()
		needed := len(g.pacUsers()) > 0
		g.mu.Unlock()
		if !needed { // withdrawn a moment ago. A restart or an update keeps browsers on the exit node
			if err := privateproxyconfig.RemoveBrowserPolicy(); err != nil {
				fmt.Fprintf(os.Stderr, "the browser policy of the exit node was not removed: %v\n", err)
			}
		}
		_ = server.Close()
	}
}

// switchSystem: no program of the system reads the PAC for others here.
func (g *guardServer) switchSystem() bool { return false }
