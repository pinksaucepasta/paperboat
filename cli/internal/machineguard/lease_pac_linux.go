package machineguard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/user"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// startLeasePAC points the Chrome-family browsers at the PAC endpoint, and serves it, while the login user has a PAC: their desktop
// has no proxy setting those read. A container has no browsers of its own.
func (g *guardServer) startLeasePAC(ctx context.Context) func() {
	if g.cfg.Container || os.Geteuid() != 0 {
		return func() {}
	}
	pac := browserPAC{serve: g.serveLeasePAC, point: privateproxyconfig.SetBrowserPolicy, remove: privateproxyconfig.RemoveBrowserPolicy}
	set := func(context.Context) error {
		g.mu.Lock()
		needed := len(g.pacUsers()) > 0
		g.mu.Unlock()
		return pac.set(needed)
	}
	if err := set(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "browsers on this desktop do not use the exit node: %v\n", err)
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
			if err := pac.set(false); err != nil {
				fmt.Fprintf(os.Stderr, "the browser policy of the exit node was not removed: %v\n", err)
			}
		}
		if pac.server != nil {
			_ = pac.server.Close()
		}
	}
}

// browserPAC is the PAC endpoint and the policy that names it.
type browserPAC struct {
	serve  func() (*http.Server, error)
	point  func(pacURL string) error
	remove func() error
	server *http.Server
}

// set never leaves the browsers pointed at an endpoint the guard does not serve.
func (p *browserPAC) set(needed bool) error {
	if needed && p.server == nil {
		server, err := p.serve()
		if err != nil {
			return errors.Join(err, p.remove())
		}
		p.server = server
	}
	if needed {
		return p.point(newLeasePACURL())
	}
	err := p.remove()
	if err == nil && p.server != nil {
		err, p.server = p.server.Close(), nil
	}
	return err
}

// loginUser reports whether uid is the user Paperboat is installed for: the policy is for every user of the computer, and no
// other may bring it about.
func (g *guardServer) loginUser(uid string) bool {
	if g.cfg.LoginUser == nil {
		return false
	}
	account, err := user.Lookup(g.cfg.LoginUser())
	return err == nil && account.Uid == uid
}

// switchSystem: no program of the system reads the PAC for others here.
func (g *guardServer) switchSystem() bool { return false }
