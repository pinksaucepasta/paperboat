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
	known  bool   // given is right: the guard may still have the PAC of a hostd before this one
	failed bool   // the last settle failed, and was logged

	loop   sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// errWithdrawLater: the guard cannot be reached now, and may still have a PAC that is no longer wanted.
var errWithdrawLater = errors.New("the machine guard could not be told that the exit node is off")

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
// Its PAC goes once the user changed the setting themselves.
func (p *linuxPAC) Recover(ctx context.Context) error {
	err := p.desktop.Recover(ctx)
	p.theirs(ctx, err)
	return err
}

// theirs withdraws after err said that the setting is the user's own: it is the browsers' too.
func (p *linuxPAC) theirs(ctx context.Context, err error) {
	if errors.Is(err, privateproxyconfig.ErrOtherProxy) || errors.Is(err, privateproxyconfig.ErrConflict) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.note(ctx, p.withdraw(ctx))
	}
}

func (p *linuxPAC) Install(ctx context.Context, url string) error {
	if err := p.desktop.Install(ctx, url); err != nil {
		p.theirs(ctx, err)
		return err
	}
	p.follow(ctx, url)
	return nil
}

func (p *linuxPAC) Refresh(ctx context.Context, url string) error {
	if err := p.desktop.Refresh(ctx, url); err != nil {
		return err
	}
	p.follow(ctx, url)
	return nil
}

// follow makes the browsers' part, which is tried again every check: the desktop's setting and the proxy work without it.
func (p *linuxPAC) follow(ctx context.Context, url string) {
	p.mu.Lock()
	p.url = url
	p.note(ctx, p.settle(ctx))
	p.mu.Unlock()
	p.loop.Lock()
	defer p.loop.Unlock()
	if p.cancel == nil {
		var loop context.Context
		loop, p.cancel = context.WithCancel(context.WithoutCancel(ctx))
		p.done = make(chan struct{})
		go p.watch(loop, p.done)
	}
}

// note logs the first of a row of failures. Called under p.mu.
func (p *linuxPAC) note(ctx context.Context, err error) {
	if err != nil && !p.failed && ctx.Err() == nil {
		slog.Warn("browsers on this desktop do not follow the exit node yet", "error", err)
	}
	p.failed = err != nil
}

// withdraw takes the PAC from the guard, also one a hostd before this one left. Called under p.mu.
func (p *linuxPAC) withdraw(ctx context.Context) error {
	if p.known && p.given == "" {
		return nil
	}
	err := p.guard.Remove(ctx)
	if err == nil {
		p.given, p.known = "", true
	}
	return err
}

// settle gives the guard the PAC while only it reaches the browsers. Called under p.mu.
func (p *linuxPAC) settle(ctx context.Context) error {
	needed, known, err := p.needsGuard(ctx)
	if err != nil || !known { // logged out: as it was
		return err
	}
	if !needed {
		return p.withdraw(ctx)
	}
	if p.given == p.url {
		return nil
	}
	p.known = false // also when the answer is lost
	err = p.guard.Install(ctx, p.url)
	if err == nil {
		p.given, p.known = p.url, true
	}
	return err
}

func (p *linuxPAC) watch(ctx context.Context, done chan struct{}) {
	defer safego.Report()
	defer close(done)
	ticker := time.NewTicker(p.check)
	defer ticker.Stop()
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
		p.note(ctx, err)
		p.mu.Unlock()
	}
}

func (p *linuxPAC) stop() {
	p.loop.Lock()
	cancel, done := p.cancel, p.done
	p.cancel = nil
	p.loop.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (p *linuxPAC) Remove(ctx context.Context) error {
	p.stop()
	p.mu.Lock()
	defer p.mu.Unlock()
	err := p.withdraw(ctx)
	if errors.Is(err, ErrMachineGuardUnavailable) {
		err = errWithdrawLater
	}
	return errors.Join(p.desktop.Remove(ctx), err)
}

// nothingToSet: also retried without a report.
func nothingToSet(err error) bool {
	return privateproxyconfig.NothingToSet(err) || privateproxyconfig.OnlyLeaf(err, errWithdrawLater)
}

// Release is for the hostd that takes over (guardPAC.Release).
func (p *linuxPAC) Release(ctx context.Context) error {
	p.stop()
	return p.release(ctx)
}
