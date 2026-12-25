package daemoncmd

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

func TestNamesCarryTheSelectedWorkspacesDomains(t *testing.T) {
	teams := &teamSharedMachines{}
	if names := teams.names("personal", nil); !names.DomainsUnknown {
		t.Fatal("before a lookup the domains must be unknown, not removed")
	}
	teams.workspaces = []clientapi.Workspace{{ID: "personal", MachineDomains: []string{"home.example.org", "boats.example.test"}}, {ID: "acme"}}
	for workspace, want := range map[string][]string{"personal": {"home.example.org", "boats.example.test"}, "acme": nil} {
		if names := teams.names(workspace, nil); !slices.Equal(names.Domains, want) || names.DomainsUnknown {
			t.Errorf("%s: %q unknown=%v, want %q", workspace, names.Domains, names.DomainsUnknown, want)
		}
	}
}

// Each domain is served once the guard proved it and stops when the server no longer lists it, without touching the others; an
// unknown state changes nothing.
func TestCoordinatorServesTheDomainsTheGuardProved(t *testing.T) {
	client := &coordinatorNameClient{}
	c := newUnsetDomainCoordinator(t, client)
	machines := []api.UserMachine{{ID: "m1", Alias: "Studio"}, {ID: "m2", Alias: "www"}}
	apply := func(unknown bool, domains ...string) {
		t.Helper()
		names := daemonrpc.NameMachines(namedMachines(machines))
		names.Domains, names.DomainsUnknown = domains, unknown
		if err := c.ApplyNamedMachines(t.Context(), machines, nil, names); err != nil {
			t.Fatal(err)
		}
	}
	prove := func(domain string) {
		client.mu.Lock()
		client.private[domain] = machineguard.PrivateDomainReady
		client.mu.Unlock()
		c.checkGuard(t.Context())
	}
	serves := func(why string, want ...string) {
		t.Helper()
		if got := c.private.served(); !slices.Equal(got, want) {
			t.Fatalf("%s: served %q, want %q", why, got, want)
		}
	}
	apply(false, "home.example.org", "short.example")
	local := c.localDomain()
	if local == "" {
		t.Fatal("no local domain")
	}
	apply(false, "home.example.org", local, "short.example")
	serves("before the guard proved any", local)
	prove("short.example")
	serves("one proved", local, "short.example")
	prove("home.example.org")
	serves("both proved", "home.example.org", local, "short.example")

	t.Cleanup(func(previous func(context.Context, string) (bool, error)) func() {
		return func() { privateNameLeadsHere = previous }
	}(privateNameLeadsHere))
	privateNameLeadsHere = func(_ context.Context, name string) (bool, error) {
		return name != "www.home.example.org", nil // www has a record of its own there
	}
	want := []sshnames.Domain{{Name: "home.example.org", Machines: []string{"studio"}}, {Name: local}, {Name: "short.example", Machines: []string{"studio", "www"}}}
	if got := c.MachineDomains(t.Context(), machines); !reflect.DeepEqual(got, want) {
		t.Fatalf("machine domains %+v, want %+v", got, want)
	}
	if got := c.MachineDomains(t.Context(), []api.UserMachine{{ID: "other", Alias: "studio"}}); len(got) != 3 || slices.Contains(got[2].Machines, "studio") {
		t.Fatalf("a name that means another machine for SSH: %+v", got)
	}
	apply(true)
	serves("a failed workspace lookup", "home.example.org", local, "short.example")
	apply(false, local, "short.example")
	serves("one removed", local, "short.example")
	apply(false, local)
	client.mu.Lock()
	held := len(client.private)
	client.mu.Unlock()
	if serves("all removed", local); held != 0 {
		t.Fatalf("the guard still holds %d", held)
	}
}
