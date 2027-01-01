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
	select {
	case url := <-guard.told:
		if url != "1" {
			t.Fatal(url)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the browsers of the new desktop stayed direct")
	}
	if err := p.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// Without an exit node there is nothing to withdraw, and a machine without a reachable guard stops without an error.
func TestLinuxRemoveWithoutAGuard(t *testing.T) {
	p := &linuxPAC{desktop: &pacStub{}, guard: &pacStub{failed: ErrMachineGuardUnavailable}}
	if err := p.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
}
