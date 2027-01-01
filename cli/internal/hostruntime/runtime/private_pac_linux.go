package runtime

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatetunnelproxy"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// desktopCheck is how often hostd looks whether the user logged in to another kind of desktop.
const desktopCheck = 10 * time.Second

// linuxPAC sets the desktop's own proxy setting, and has the machine guard serve the browsers where they read none. The two are
// apart, so that a conflict over the setting never leaves the guard serving a PAC that is no longer wanted.
type linuxPAC struct {
	desktop privatetunnelproxy.PACConfigurator
	// needsGuard is LinuxAdapter.NeedsPolicy.
	needsGuard func(context.Context) (needed, known bool, err error)
	guard      privatetunnelproxy.PACConfigurator
	release    func(context.Context) error
	check      time.Duration

	mu     sync.Mutex
	url    string
	given  string // the address whose PAC the guard has
	cancel context.CancelFunc
	done   chan struct{}
}

func newPlatformPrivatePAC(stateRoot string) (privatetunnelproxy.PACConfigurator, error) {
	if home, err := os.UserHomeDir(); err == nil {
		if err := privateproxyconfig.KeepKDEFile(home); err != nil {
			slog.Warn("a browser that is open now follows the exit node only after it is opened again", "error", err)
		}
	}
	manager, err := privateproxyconfig.NewPlatformManager(stateRoot)
	if err != nil {
		return nil, err
	}
	guard := machineGuardPAC()
	adapter := privateproxyconfig.NewLinuxAdapter(privateproxyconfig.ExecRunner{}, os.Getenv)
	return &linuxPAC{desktop: manager, needsGuard: adapter.NeedsPolicy, guard: guard, release: guard.Release, check: desktopCheck}, nil
}

// Recover leaves the guard alone: it refuses what a hostd that is away routed, instead of letting browsers go direct.
func (p *linuxPAC) Recover(ctx context.Context) error { return p.desktop.Recover(ctx) }

func (p *linuxPAC) Install(ctx context.Context, url string) error {
	if err := p.desktop.Install(ctx, url); err != nil {
		return err
	}
	return p.follow(ctx, url)
}

func (p *linuxPAC) Refresh(ctx context.Context, url string) error {
	if err := p.desktop.Refresh(ctx, url); err != nil {
		return err
	}
	return p.follow(ctx, url)
}

func (p *linuxPAC) follow(ctx context.Context, url string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.url = url
	if p.cancel == nil {
		var loop context.Context
		loop, p.cancel = context.WithCancel(context.WithoutCancel(ctx))
		p.done = make(chan struct{})
		go p.watch(loop, p.done)
	}
	return p.settle(ctx)
}

// settle gives the guard the PAC while only it reaches the browsers. Called under p.mu.
func (p *linuxPAC) settle(ctx context.Context) error {
	needed, known, err := p.needsGuard(ctx)
	if err != nil || !known { // logged out: as it was
		return err
	}
	switch {
	case needed && p.given != p.url:
		if err := p.guard.Install(ctx, p.url); err != nil {
			return err
		}
		p.given = p.url
	case !needed && p.given != "":
		if err := p.guard.Remove(ctx); err != nil {
			return err
		}
		p.given = ""
	}
	return nil
}

func (p *linuxPAC) watch(ctx context.Context, done chan struct{}) {
	defer safego.Report()
	defer close(done)
	ticker := time.NewTicker(p.check)
	defer ticker.Stop()
	failed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		p.mu.Lock()
		attempt, cancel := context.WithTimeout(ctx, desktopCheck)
		err := p.settle(attempt)
		cancel()
		p.mu.Unlock()
		if err != nil && !failed && ctx.Err() == nil {
			slog.Warn("browsers on this desktop do not follow the exit node yet", "error", err)
		}
		failed = err != nil
	}
}

func (p *linuxPAC) stop() {
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.cancel = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// Remove always withdraws from the guard, which may still have the PAC of a hostd before this one.
func (p *linuxPAC) Remove(ctx context.Context) error {
	p.stop()
	p.mu.Lock()
	defer p.mu.Unlock()
	err := p.guard.Remove(ctx)
	if err == nil {
		p.given = ""
	} else if p.given == "" && errors.Is(err, ErrMachineGuardUnavailable) { // no guard, so nothing to withdraw
		err = nil
	}
	return errors.Join(p.desktop.Remove(ctx), err)
}

// Release is for the hostd that takes over (guardPAC.Release).
func (p *linuxPAC) Release(ctx context.Context) error {
	p.stop()
	return p.release(ctx)
}
