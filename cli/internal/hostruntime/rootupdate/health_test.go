package rootupdate

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// An update is confirmed only if the new version is no worse than the host was just before the swap (old
// unixParticipantReady, 5de27f71b6 updated/activation_unix.go:723), and the rollback reason names the degraded
// health items (old degradedSteps, hostruntimecmd/supplied_validate_unix.go:71). A release rolled back only because
// the host lost its sign-in is not marked bad: a logout or a session revoked on the server would block it for good.
func TestUpdateConfirmationComparesWithThePreSwapBaseline(t *testing.T) {
	ready := Health{State: "ready", Version: oldVersion, Machines: 3}
	for name, tc := range map[string]struct {
		baseline, after Health
		rollback        string // "" = confirmed
	}{
		"ready":                       {ready, Health{State: "ready", Version: newVersion, Machines: 1}, ""},
		"degraded where it was ready": {ready, Health{State: "degraded", Version: newVersion, Machines: 3, Codes: []string{"peer_authority", "machine_services", "peer_authority"}}, "came up degraded (peer authority, machine services)"},
		"already degraded here": {Health{State: "degraded", Version: oldVersion, Codes: []string{"recipe"}},
			Health{State: "degraded", Version: newVersion, Codes: []string{"recipe"}}, ""},
		"offline, every machine kept": {ready, Health{State: "degraded", Version: newVersion, Machines: 3, Codes: []string{"control_plane_unavailable"}}, ""},
		"offline with relay failover": {ready, Health{State: "degraded", Version: newVersion, Machines: 3, Codes: []string{"control_plane_unavailable", "relay_failover"}}, ""},
		"maintenance":                 {ready, Health{State: "degraded", Version: newVersion, Machines: 3, Codes: []string{"maintenance"}}, ""},
		"offline, fewer machines":     {ready, Health{State: "degraded", Version: newVersion, Machines: 1, Codes: []string{"control_plane_unavailable"}}, "lists 1 of the 3 machines"},
		"a new item where it was degraded": {Health{State: "degraded", Version: oldVersion, Codes: []string{"recipe"}},
			Health{State: "degraded", Version: newVersion, Codes: []string{"recipe", "peer_authority"}}, "came up degraded (recipe, peer authority)"},
		"still awaiting enrollment": {Health{State: "awaiting_enrollment", Version: oldVersion},
			Health{State: "awaiting_enrollment", Version: newVersion}, ""},
		"signed out by the update": {ready, Health{State: "awaiting_enrollment", Version: newVersion, Codes: []string{"authentication_required"}}, "is awaiting enrollment"},
		"signed out and degraded":  {ready, Health{State: "awaiting_enrollment", Version: newVersion, Codes: []string{"authentication_required", "peer_authority"}}, "is awaiting enrollment"},
		"another version answers":  {ready, Health{State: "ready", Version: oldVersion}, "runs version " + oldVersion},
	} {
		t.Run(name, func(t *testing.T) {
			h := setup(t, oldVersion)
			h.deps.Probe = func(context.Context) (Health, error) { return tc.baseline, nil }
			if _, err := New(h.deps).Now(context.Background()); err != nil {
				t.Fatal(err)
			}
			h.waitExit()
			if pending, err := readPending(); err != nil || pending == nil || pending.Baseline == nil || pending.Baseline.State != tc.baseline.State {
				t.Fatalf("the baseline was not recorded before the swap: %+v %v", pending, err)
			}
			next := h.deps
			next.Version = newVersion
			next.SettleLimit = 30 * time.Millisecond
			next.Probe = func(context.Context) (Health, error) { return tc.after, nil }
			err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return true })
			last, _ := readLast()
			if tc.rollback == "" {
				if err != nil || last == nil || last.Result != "updated" {
					t.Fatalf("not confirmed: %v %+v", err, last)
				}
				return
			}
			if !errors.Is(err, ErrRolledBack) || last == nil || last.Result != "rolled_back" || !strings.Contains(last.Error, tc.rollback) {
				t.Fatalf("want a rollback naming %q: %v %+v", tc.rollback, err, last)
			}
			if got := h.read(h.binary); got != "old binary" {
				t.Fatalf("binary not restored: %q", got)
			}
			if bad, err := isBad(newVersion); err != nil || bad == (name == "signed out by the update") {
				t.Fatalf("release marked bad=%v (%v) after %q", bad, err, last.Error)
			}
		})
	}
}

// An owner who switches the machine off (pb daemon stop) while the update settles is not a failed update: no host
// child reports then, as when it was switched off before the confirmation started.
func TestUpdateSwitchedOffWhileSettlingIsConfirmed(t *testing.T) {
	h := setup(t, oldVersion)
	h.deps.Probe = func(context.Context) (Health, error) { return Health{State: "ready", Version: oldVersion}, nil }
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	next.SettleLimit = 5 * time.Second
	next.Probe = func(context.Context) (Health, error) {
		if err := os.WriteFile(statedir.OfflineFile(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return Health{}, errors.New("the host child is not ready")
	}
	if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return true }); err != nil {
		t.Fatalf("switched off while settling: %v", err)
	}
}

// A host that was not running (or still starting) before the swap has no baseline: readiness alone confirms. A report
// that settles within the limit (a "starting" snapshot first) is waited for.
func TestUpdateWithoutBaselineOrSettlingReportConfirms(t *testing.T) {
	for name, before := range map[string]func(context.Context) (Health, error){
		"not running": func(context.Context) (Health, error) { return Health{}, errors.New("no host child") },
		"starting":    func(context.Context) (Health, error) { return Health{State: "starting", Version: oldVersion}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := setup(t, oldVersion)
			h.deps.Probe = before
			if _, err := New(h.deps).Now(context.Background()); err != nil {
				t.Fatal(err)
			}
			h.waitExit()
			next := h.deps
			next.Version = newVersion
			next.Probe = func(context.Context) (Health, error) { return Health{State: "degraded", Version: newVersion}, nil }
			if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return true }); err != nil {
				t.Fatalf("an update without a baseline was not confirmed: %v", err)
			}
		})
	}
	h := setup(t, oldVersion)
	h.deps.Probe = func(context.Context) (Health, error) { return Health{State: "ready", Version: oldVersion}, nil }
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	next := h.deps
	next.Version = newVersion
	next.SettleLimit = 5 * time.Second
	reports := 0
	next.Probe = func(context.Context) (Health, error) {
		reports++
		if reports < 3 {
			return Health{State: "starting", Version: newVersion}, nil
		}
		return Health{State: "ready", Version: newVersion}, nil
	}
	if err := New(next).ConfirmOrRollback(context.Background(), func(context.Context) bool { return true }); err != nil || reports != 3 {
		t.Fatalf("a settling report: %v after %d reports", err, reports)
	}
}
