//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// Pairing waited for the new daemon to be "ready" and reported "Machine pairing failed while binding the
// local daemon" when its first inventory refresh could not reach a slow control plane, though the machine
// was bound and worked (a test VM/a test VM containers, 2026-10-22).
func TestBoundDaemonServesWhenOnlyTheControlPlaneIsUnreachable(t *testing.T) {
	const version = "dev-test"
	for name, test := range map[string]struct {
		probe localdaemon.UpdateProbe
		want  bool
	}{
		"ready":                     {localdaemon.UpdateProbe{Running: true, Version: version, State: "ready"}, true},
		"control plane unreachable": {localdaemon.UpdateProbe{Running: true, Version: version, State: "degraded", ControlPlaneUnavailableOnly: true}, true},
		"degraded otherwise":        {localdaemon.UpdateProbe{Running: true, Version: version, State: "degraded"}, true},
		// a test VM, 2026-11-05: a second OS user's pair failed on a daemon whose only item was its local access.
		"local access only":      {localdaemon.UpdateProbe{Running: true, Version: version, State: "degraded", Health: []string{"local_access_unavailable"}}, true},
		"local access and other": {localdaemon.UpdateProbe{Running: true, Version: version, State: "degraded", Health: []string{"local_access_unavailable", "machine_list_unavailable"}}, true},
		// GO-6H/GO-67, 2026-12-07: pair failed after 60 s on an enrolled daemon retrying its local machine list.
		"machine list unavailable": {localdaemon.UpdateProbe{Running: true, Version: version, State: "degraded", Health: []string{"machine_list_unavailable", "machine_services"}, HealthTitles: []string{"Paperboat could not read your machine list on this computer", "Reading the services your machines publish"}}, true},
		"degraded, old version":    {localdaemon.UpdateProbe{Running: true, Version: "dev-old", State: "degraded", Health: []string{"machine_list_unavailable"}}, false},
		"still starting":           {localdaemon.UpdateProbe{Running: true, Version: version, State: "starting"}, true},
		"not enrolled":             {localdaemon.UpdateProbe{Running: true, Version: version, State: "awaiting_enrollment"}, false},
		"not enrolled, signed out": {localdaemon.UpdateProbe{Running: true, Version: version, State: "awaiting_enrollment", Health: []string{"authentication_required"}}, false},
		"old daemon":               {localdaemon.UpdateProbe{Running: true, Version: "dev-old", State: "ready"}, false},
		"not running":              {localdaemon.UpdateProbe{Version: version, State: "ready"}, false},
	} {
		if got := boundDaemonServing(test.probe, version); got != test.want {
			t.Errorf("%s: serving=%t, want %t", name, got, test.want)
		}
	}
}

// Pairing must wait at least for the new daemon's first refresh, or a slow control plane makes a
// successful pair report failure while the daemon still says "starting".
func TestPairingWaitsForTheDaemonsFirstRefresh(t *testing.T) {
	if daemonBindWindow < localdaemon.FirstRefreshBudget+20*time.Second {
		t.Fatalf("bind window %v leaves no room for service start before the daemon's first refresh (%v)", daemonBindWindow, localdaemon.FirstRefreshBudget)
	}
}

// C020 (round 9, Linux test machine): `pb setup` returned while its daemon was still starting, so `pb doctor` right
// after it said degraded. Pairing waits, bounded, for a bound daemon to leave "starting", and says so
// when it has not instead of claiming the runtime is ready.
func TestPairingWaitsForAStartingDaemonToSettle(t *testing.T) {
	probeAfter := func(states ...string) func(context.Context) (localdaemon.UpdateProbe, error) {
		calls := 0
		return func(context.Context) (localdaemon.UpdateProbe, error) {
			state := states[min(calls, len(states)-1)]
			calls++
			return localdaemon.UpdateProbe{Running: true, Version: "dev-test", State: state}, nil
		}
	}
	if got := pairedMessage(t.Context(), probeAfter("starting", "starting", "ready")); got != "Paperboat machine runtime is ready." {
		t.Fatalf("a daemon that becomes ready: %q", got)
	}
	if _, ok := awaitBoundDaemonSettled(t.Context(), probeAfter("starting", "degraded")); !ok {
		t.Fatal("a degraded daemon has settled; pb status and pb doctor show why")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if _, ok := awaitBoundDaemonSettled(ctx, probeAfter("starting")); ok {
		t.Fatal("a daemon that is still starting has not settled")
	}
	if ctx.Err() == nil {
		t.Fatal("the wait must last until its bound")
	}
	if daemonSettleWindow > 2*time.Minute {
		t.Fatalf("settle window %v is not bounded tightly enough for an interactive pair", daemonSettleWindow)
	}
}

// a test VM, 2026-11-05: a pair bound to a daemon degraded in its local access names the failing step instead of
// claiming the runtime is ready (or failing as an unexpected error).
func TestPairingOnADegradedDaemonNamesTheFailingStep(t *testing.T) {
	title := "Local machine access is unavailable: the machine names step failed"
	probe := func(context.Context) (localdaemon.UpdateProbe, error) {
		return localdaemon.UpdateProbe{Running: true, Version: "dev-test", State: "degraded", Health: []string{"local_access_unavailable"}, HealthTitles: []string{title}}, nil
	}
	got := pairedMessage(t.Context(), probe)
	if !strings.Contains(got, title) || !strings.Contains(got, "pb doctor") || strings.Contains(got, "is ready") {
		t.Fatalf("message=%q", got)
	}
}

// GO-6H: a pair bound to a daemon degraded for any reason still says so instead of claiming it is ready.
func TestPairingOnAMachineListDegradedDaemonSaysDegraded(t *testing.T) {
	title := "Paperboat could not read your machine list on this computer"
	probe := func(context.Context) (localdaemon.UpdateProbe, error) {
		return localdaemon.UpdateProbe{Running: true, Version: "dev-test", State: "degraded", Health: []string{"machine_list_unavailable"}, HealthTitles: []string{title}}, nil
	}
	got := pairedMessage(t.Context(), probe)
	if !strings.Contains(got, "Paperboat is paired, but its local service is degraded: "+title) || strings.Contains(got, "is ready") {
		t.Fatalf("message=%q", got)
	}
}
