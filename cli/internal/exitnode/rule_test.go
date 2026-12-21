package exitnode

import (
	"errors"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
)

func exitSnapshot(exitNode bool) []api.MachineServicesMachine {
	return []api.MachineServicesMachine{{MachineID: "mch_exit1", Alias: "exit-box", ExitNode: exitNode}}
}

func exitMachines(online bool) []api.UserMachine {
	return []api.UserMachine{{ID: "mch_exit1", Alias: "exit-box", Online: online}}
}

// The rule plugged into D1's route table routes only while the selection is offered and online, and stops at
// once (no reconcile needed) when pb exit off removes the selection.
func TestRuleRoutesOnlyAnActiveExitThroughTheRouteTable(t *testing.T) {
	path := Path(t.TempDir())
	var reported []State
	rule := NewRule(path, func() ([]netip.Prefix, bool) { return []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, true }, func(s Status) { reported = append(reported, s.State) })
	router := lanroute.NewRouter(nil)
	router.SetExit(rule)
	var _ lanroute.ExitRule = rule

	assertCarries := func(step string, want bool) {
		t.Helper()
		target, err := router.Resolve("example.com", 443)
		routes, _ := router.LANRoutes(t.Context())
		if want {
			if err != nil || target.Kind != lanroute.KindExit || target.MachineID != "mch_exit1" || target.Address != "example.com:443" {
				t.Fatalf("%s: Resolve = %+v %v", step, target, err)
			}
			if !strings.HasSuffix(routes.Exit, "return proxy;\n") || rule.MachineID() != "mch_exit1" {
				t.Fatalf("%s: PAC statements %q", step, routes.Exit)
			}
			for _, local := range []string{"192.168.1.10", "203.0.113.9", "printer.local", "app.homelab.example.test"} {
				if _, err := router.Resolve(local, 80); !errors.Is(err, lanroute.ErrNotRouted) {
					t.Fatalf("%s: local %s went to the exit: %v", step, local, err)
				}
			}
			return
		}
		if !errors.Is(err, lanroute.ErrNotRouted) || routes.Exit != "" || rule.MachineID() != "" || rule.Routes("example.com") {
			t.Fatalf("%s: an exit that carries nothing still routes: %+v %v exit=%q", step, target, err, routes.Exit)
		}
	}

	if err := Save(path, Selection{MachineID: "mch_exit1", Alias: "exit-box", SelectedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	assertCarries("before the first reconcile", false)
	rule.Observe(exitMachines(true), exitSnapshot(true), "example.test")
	assertCarries("offered and online", true)
	rule.Observe(exitMachines(false), exitSnapshot(true), "example.test")
	assertCarries("offline", false)
	rule.Observe(exitMachines(true), exitSnapshot(true), "example.test")
	assertCarries("back online", true)
	rule.Observe(exitMachines(true), exitSnapshot(false), "example.test")
	assertCarries("offer withdrawn", false)
	rule.Observe(exitMachines(true), exitSnapshot(true), "example.test")
	assertCarries("offered again", true)
	if _, err := Clear(path); err != nil {
		t.Fatal(err)
	}
	assertCarries("pb exit off", false)
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertCarries("corrupt selection", false)

	want := []State{Active, Offline, Active, NotAllowed, Active, Off}
	if len(reported) != len(want) {
		t.Fatalf("reported %v, want %v", reported, want)
	}
	for i := range want {
		if reported[i] != want[i] {
			t.Fatalf("reported %v, want %v", reported, want)
		}
	}
}
