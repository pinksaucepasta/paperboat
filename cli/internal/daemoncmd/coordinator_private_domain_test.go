package daemoncmd

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

func TestNamesCarryTheSelectedWorkspacesReadyDomain(t *testing.T) {
	teams := &teamSharedMachines{}
	if names := teams.names("personal", nil); !names.DomainUnknown {
		t.Fatal("before a lookup the domain must be unknown, not removed")
	}
	teams.workspaces = []clientapi.Workspace{
		{ID: "personal", PrivateDomain: "home.example.org", PrivateDomainReady: true}, {ID: "acme", PrivateDomain: "lab.example.org"},
	}
	for workspace, want := range map[string]string{"personal": "home.example.org", "acme": ""} {
		if names := teams.names(workspace, nil); names.Domain != want || names.DomainUnknown {
			t.Errorf("%s: %q unknown=%v, want %q", workspace, names.Domain, names.DomainUnknown, want)
		}
	}
}

// The own domain is served only once the guard proved it, and stops with the workspace's record; an unknown state changes nothing.
func TestCoordinatorServesTheOwnDomainTheGuardProved(t *testing.T) {
	client := &coordinatorNameClient{}
	c := newUnsetDomainCoordinator(t, client)
	machines := []api.UserMachine{{ID: "m1", Alias: "Studio"}, {ID: "m2", Alias: "www"}}
	apply := func(domain string, unknown bool) {
		t.Helper()
		names := daemonrpc.NameMachines(namedMachines(machines))
		names.Domain, names.DomainUnknown = domain, unknown
		if err := c.ApplyNamedMachines(t.Context(), machines, nil, names); err != nil {
			t.Fatal(err)
		}
	}
	apply("home.example.org", false)
	if c.private.served() != "" {
		t.Fatal("served before the guard proved it")
	}
	client.mu.Lock()
	client.private["home.example.org"] = machineguard.PrivateDomainReady
	client.mu.Unlock()
	c.checkGuard(t.Context())
	if c.private.served() != "home.example.org" {
		t.Fatal("not served although the guard proved it")
	}
	t.Cleanup(func(previous func(context.Context, string) (bool, error)) func() {
		return func() { privateNameLeadsHere = previous }
	}(privateNameLeadsHere))
	var asked int
	privateNameLeadsHere = func(_ context.Context, name string) (bool, error) {
		return name == "studio.home.example.org", nil // www has a record of its own
	}
	if domain, names := c.OwnNames(t.Context(), machines); domain != "home.example.org" || !slices.Equal(names, []string{"studio"}) {
		t.Fatalf("own names %q %q", domain, names)
	}
	privateNameLeadsHere = func(context.Context, string) (bool, error) { asked++; return false, errors.New("no network") }
	if _, names := c.OwnNames(t.Context(), machines); !slices.Equal(names, []string{"studio"}) || asked != 0 {
		t.Fatalf("a known name was asked about again (%d) or lost: %q", asked, names)
	}
	c.private.names["studio.home.example.org"] = privateName{here: true, at: time.Now().Add(-2 * privateNameHere)}
	if _, names := c.OwnNames(t.Context(), machines); !slices.Equal(names, []string{"studio"}) || asked != 1 {
		t.Fatalf("without an answer the last one must stand: %q (%d asked)", names, asked)
	}
	if _, names := c.OwnNames(t.Context(), []api.UserMachine{{ID: "other", Alias: "studio"}}); len(names) != 0 {
		t.Fatalf("a name that means another machine for SSH: %q", names)
	}
	apply("", true)
	if c.private.served() != "home.example.org" {
		t.Fatal("a failed workspace lookup took the domain away")
	}
	apply("", false)
	client.mu.Lock()
	held := len(client.private)
	client.mu.Unlock()
	if c.private.served() != "" || held != 0 {
		t.Fatalf("the removed domain is still served (%q) or held by the guard (%d)", c.private.served(), held)
	}
}
