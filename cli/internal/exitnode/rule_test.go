package exitnode

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func exitSnapshot(exitNode bool) []api.MachineServicesMachine {
	if !exitNode {
		return offeredIn()
	}
	return offeredIn("personal")
}

func offeredIn(workspaces ...string) []api.MachineServicesMachine {
	return []api.MachineServicesMachine{{MachineID: "mch_exit1", Alias: "exit-box", ExitNode: len(workspaces) > 0, ExitWorkspaces: workspaces}}
}

func selectedMachine(r *Rule) string {
	machine, _ := r.Selected()
	return machine
}

func exitMachines(online bool) []api.UserMachine {
	return []api.UserMachine{{ID: "mch_exit1", Alias: "exit-box", Online: online}}
}

// The rule plugged into the route table: a selected exit always takes its traffic, and refuses it while the machine
// cannot carry it, so nothing goes direct unseen. Only pb exit off (no reconcile needed) sends it direct again.
func TestSelectedExitRefusesInsteadOfGoingDirect(t *testing.T) {
	path := Path(t.TempDir())
	networks := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	readable := true
	var reported []State
	rule := NewRule(path, func() ([]netip.Prefix, bool) { return networks, readable }, func(s Status) { reported = append(reported, s.State) })
	dialed := 0
	router := lanroute.NewRouter(func(_ context.Context, target lanroute.Target) (net.Conn, error) {
		if target.Offline { // not in use just before
			return nil, lanroute.ErrOffline
		}
		dialed++
		if target.Kind != lanroute.KindExit || target.MachineID != "mch_exit1" || target.Workspace != "personal" || target.Address != "example.com:443" {
			t.Errorf("target %+v", target)
		}
		near, far := net.Pipe()
		_ = far.Close()
		return near, nil
	})
	router.SetExit(rule)

	routed := func(step string, want error) {
		t.Helper()
		if routes, _ := router.LANRoutes(t.Context()); !strings.HasSuffix(routes.Exit, "return proxy;\n") || strings.Contains(routes.Exit, "proxy;DIRECT") {
			t.Fatalf("%s: PAC statements %q", step, routes.Exit)
		}
		before := dialed
		conn, err := router.OpenLAN(t.Context(), "example.com", 443)
		if conn != nil {
			_ = conn.Close()
		}
		if !errors.Is(err, want) || (want == nil) != (dialed == before+1) {
			t.Fatalf("%s: err=%v want %v, dialed %d", step, err, want, dialed-before)
		}
		if errors.Is(err, lanroute.ErrExitOff) {
			t.Fatalf("%s: a selected exit node counts as off", step)
		}
		if want != nil && !strings.Contains(err.Error(), "pb exit off") {
			t.Fatalf("%s: %q does not say how to go direct again", step, err)
		}
		for _, local := range []string{"192.168.1.10", "203.0.113.9", "printer.local", "console.example.org"} {
			if _, err := router.Resolve(local, 80); !errors.Is(err, lanroute.ErrNotRouted) {
				t.Fatalf("%s: local %s went to the exit: %v", step, local, err)
			}
		}
	}
	direct := func(step string, off bool) {
		t.Helper()
		if _, err := router.Resolve("example.com", 443); errors.Is(err, lanroute.ErrExitOff) != off {
			t.Fatalf("%s: the proxy may connect directly for a browser with the old PAC: %v, want %v", step, err, off)
		}
		if _, err := router.Resolve("192.168.1.10", 443); errors.Is(err, lanroute.ErrExitOff) {
			t.Fatalf("%s: the proxy would dial the local network", step)
		}
		routes, _ := router.LANRoutes(t.Context())
		if _, err := router.Resolve("example.com", 443); !errors.Is(err, lanroute.ErrNotRouted) || routes.Exit != "" || selectedMachine(rule) != "" {
			t.Fatalf("%s: still routed: %v exit=%q", step, err, routes.Exit)
		}
	}

	direct("nothing selected", true)
	if err := Save(path, Selection{MachineID: "mch_exit1", Alias: "exit-box", Workspace: "personal", SelectedAt: time.Now(), Direct: []string{"console.example.org"}}); err != nil {
		t.Fatal(err)
	}
	routed("before the first list: the server decides", nil)
	rule.Observe(exitMachines(true), exitSnapshot(true), "example.test")
	routed("offered and online", nil)
	if _, err := router.Resolve("app.homelab.example.test", 443); !errors.Is(err, lanroute.ErrNotRouted) {
		t.Fatalf("a Paperboat name went to the exit: %v", err)
	}
	rule.Observe(exitMachines(false), exitSnapshot(true), "example.test")
	routed("offline", lanroute.ErrOffline)
	rule.Observe(exitMachines(true), exitSnapshot(true), "example.test")
	routed("back online", nil)
	rule.Observe(exitMachines(true), exitSnapshot(false), "example.test")
	routed("offer withdrawn", lanroute.ErrNoAccess)
	rule.Observe(exitMachines(true), offeredIn("team-b"), "example.test")
	routed("offered only in another workspace", lanroute.ErrNoAccess)
	rule.Observe(exitMachines(true), exitSnapshot(true), "example.test")
	routed("offered again", nil)

	// Another network: the PAC follows this computer's addresses at the next read.
	networks = []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("198.51.100.0/24")}
	if !strings.Contains(rule.PAC(), `"198.51.100.0"`) || rule.Routes("198.51.100.7") {
		t.Fatal("the rule kept the old network")
	}
	readable = false
	if rule.PAC() == "" || rule.Routes("example.com") {
		t.Fatal("unreadable networks must be refused by the proxy, not sent direct")
	}
	readable = true

	if _, err := Clear(path); err != nil {
		t.Fatal(err)
	}
	direct("pb exit off", true)
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	direct("unreadable after off: the PAC stays direct, the proxy refuses", false)

	if want := []State{Active, Offline, Active, NotAllowed, Active, Off}; !slices.Equal(reported, want) {
		t.Fatalf("reported %v, want %v", reported, want)
	}
}

// A selection that cannot be read is never taken for "off": the last one stays, and without one everything is refused.
func TestUnreadableSelectionNeverGoesDirect(t *testing.T) {
	path := Path(t.TempDir())
	none := func() ([]netip.Prefix, bool) { return nil, true }
	if err := Save(path, Selection{MachineID: "mch_exit1", Alias: "exit-box", Workspace: "personal", SelectedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	rule := NewRule(path, none, nil)
	if selectedMachine(rule) != "mch_exit1" {
		t.Fatal("not selected")
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if selectedMachine(rule) != "mch_exit1" || rule.PAC() == "" {
		t.Fatal("a damaged file dropped the exit node")
	}
	fresh := NewRule(path, none, nil)
	if fresh.PAC() == "" || !fresh.Routes("example.com") || !errors.Is(fresh.Unusable(), lanroute.ErrNoAccess) {
		t.Fatalf("a damaged file at start sends traffic direct: %v", fresh.Unusable())
	}
	if _, err := Clear(path); err != nil || fresh.PAC() != "" || fresh.Unusable() != nil {
		t.Fatalf("turning the exit node off: %v", err)
	}
}

// The menu bar app lists what the rule last observed; a machine offered, withdrawn or renamed is a change it must hear
// of, presence is not (that arrives with an inventory refresh of its own).
func TestRuleListsTheNodesAndReportsChanges(t *testing.T) {
	rule := NewRule(Path(t.TempDir()), func() ([]netip.Prefix, bool) { return nil, true }, nil)
	for _, step := range []struct {
		name                     string
		online, offered, changed bool
		listed                   int
	}{
		{"none offered", true, false, false, 0}, {"offered", true, true, true, 1}, {"the same again", true, true, false, 1},
		{"offline", false, true, false, 1}, {"withdrawn", true, false, true, 0},
	} {
		if changed := rule.Observe(exitMachines(step.online), exitSnapshot(step.offered), ""); changed != step.changed {
			t.Errorf("%s: changed %v", step.name, changed)
		}
		nodes := rule.Nodes()
		if len(nodes) != step.listed || step.listed == 1 && !reflect.DeepEqual(nodes[0], localapi.ExitNode{ID: "mch_exit1", Name: "exit-box", Online: step.online, Workspaces: []string{"personal"}}) {
			t.Errorf("%s: nodes %+v", step.name, nodes)
		}
	}
}
