package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
)

// pacStub is a configurator that has one address, or none.
type pacStub struct {
	url    string
	failed error
	told   chan string
}

func (s *pacStub) Recover(context.Context) error { return nil }
func (s *pacStub) Install(_ context.Context, url string) error {
	if s.failed == nil {
		s.url = url
		s.tell()
	}
	return s.failed
}
func (s *pacStub) Refresh(ctx context.Context, url string) error { return s.Install(ctx, url) }
func (s *pacStub) Remove(context.Context) error {
	if s.failed == nil {
		s.url = ""
		s.tell()
	}
	return s.failed
}
func (s *pacStub) tell() {
	if s.told != nil {
		s.told <- s.url
	}
}

func TestLinuxGuardServesTheBrowsersOnlyWhereTheyReadNoSetting(t *testing.T) {
	desktop, guard := &pacStub{}, &pacStub{}
	needed, known := true, true
	p := &linuxPAC{desktop: desktop, guard: guard, check: time.Hour, release: func(context.Context) error { return nil },
		needsGuard: func(context.Context) (bool, bool, error) { return needed, known, nil }}
	is := func(step, inDesktop, inGuard string) {
		t.Helper()
		if desktop.url != inDesktop || guard.url != inGuard {
			t.Fatalf("%s: desktop %q, guard %q", step, desktop.url, guard.url)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.Install(t.Context(), "1"))
	is("Xfce", "1", "1")
	must(p.Refresh(t.Context(), "2"))
	is("a new address", "2", "2")
	needed, known = false, false
	must(p.Refresh(t.Context(), "2"))
	is("logged out", "2", "2")
	known = true
	must(p.Refresh(t.Context(), "2"))
	is("GNOME", "2", "")
	needed = true
	must(p.Refresh(t.Context(), "2"))
	// The user changed the desktop's setting: it stays, and the guard has nothing left that would block the browser.
	desktop.failed = privateproxyconfig.ErrConflict
	if err := p.Remove(t.Context()); !errors.Is(err, privateproxyconfig.ErrConflict) {
		t.Fatal(err)
	}
	is("off after a conflict", "2", "")
}

func TestLinuxGuardFollowsALoginToAnotherDesktop(t *testing.T) {
	guard := &pacStub{told: make(chan string, 1)}
	answers := make(chan bool, 2)
	answers <- false // GNOME
	answers <- true  // Xfce
	p := &linuxPAC{desktop: &pacStub{}, guard: guard, check: time.Millisecond, release: func(context.Context) error { return nil },
		needsGuard: func(context.Context) (bool, bool, error) {
			select {
			case needed := <-answers:
				return needed, true, nil
			default:
				return false, false, nil
			}
		}}
	if err := p.Install(t.Context(), "1"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"", "1"} { // on GNOME what an earlier hostd left goes
		select {
		case url := <-guard.told:
			if url != want {
				t.Fatalf("%q, want %q", url, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the browsers of the new desktop stayed direct")
		}
	}
	if err := p.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// The guard may have the PAC of a hostd that crashed: it refuses everything, and goes as soon as it is not wanted.
func TestLinuxPACOfAnEarlierHostdIsWithdrawn(t *testing.T) {
	on := func(needed bool) func(context.Context) (bool, bool, error) {
		return func(context.Context) (bool, bool, error) { return needed, true, nil }
	}
	release := func(context.Context) error { return nil }
	for name, desktop := range map[string]*pacStub{"GNOME": {}, "another proxy": {failed: privateproxyconfig.ErrOtherProxy}} {
		guard := &pacStub{url: "kept"}
		p := &linuxPAC{desktop: desktop, guard: guard, check: time.Hour, release: release, needsGuard: on(false)}
		if err := p.Install(t.Context(), "1"); !errors.Is(err, desktop.failed) || guard.url != "" {
			t.Errorf("%s: %v, guard %q", name, err, guard.url)
		}
		if err := p.Release(t.Context()); err != nil {
			t.Error(err)
		}
	}
	guard := &pacStub{url: "kept", failed: ErrMachineGuardUnavailable}
	p := &linuxPAC{desktop: &pacStub{}, guard: guard, needsGuard: on(false)}
	if err := p.Remove(t.Context()); !nothingToSet(err) {
		t.Fatalf("not tried again quietly: %v", err)
	}
	guard.failed = nil
	if err := p.Remove(t.Context()); err != nil || guard.url != "" {
		t.Fatalf("%v, guard %q", err, guard.url)
	}
}

// The user changed the desktop's setting, and hostd crashed: the kept PAC does not outlive the next start.
func TestLinuxRecoverAfterTheUsersChangeWithdraws(t *testing.T) {
	guard := &pacStub{url: "kept"}
	p := &linuxPAC{desktop: &conflictedDesktop{}, guard: guard}
	if err := p.Recover(t.Context()); !nothingToSet(err) || guard.url != "" {
		t.Fatalf("%v, guard %q", err, guard.url)
	}
}

type conflictedDesktop struct{ pacStub }

func (*conflictedDesktop) Recover(context.Context) error { return privateproxyconfig.ErrConflict }

// The desktop's setting and the proxy do not wait for the guard, which gets the PAC once it is there.
func TestLinuxWorksWhileTheGuardIsAway(t *testing.T) {
	guard := &pacStub{failed: ErrMachineGuardUnavailable, told: make(chan string, 1)}
	p := &linuxPAC{desktop: &pacStub{}, guard: guard, check: time.Millisecond, release: func(context.Context) error { return nil },
		needsGuard: func(context.Context) (bool, bool, error) { return true, true, nil }}
	if err := p.Install(t.Context(), "1"); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	guard.failed = nil
	p.mu.Unlock()
	select {
	case <-guard.told:
	case <-time.After(10 * time.Second):
		t.Fatal("the guard never got the PAC")
	}
	if err := p.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
}
