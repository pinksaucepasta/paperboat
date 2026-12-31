package recipes

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// The people a recipe names on a tunnel come from the stored recipe, only for a tunnel its machine made from that entry, and
// follow every edit.
func TestRecipeTunnelPeople(t *testing.T) {
	f := newFixture(t)
	created := f.recipe("ci", `{"tunnels": [{"target": "3000", "allow": ["ana@example.test", "ben@example.test"]}]}`)
	other := "mrcoth_" + f.account
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,last_seen_at)
	 VALUES($1,$2,$1,'other','linux','amd64','/w','online','occupied',true,now())`, other, f.account)
	tunnel := func(name, machine string) string {
		id := "tun_rc_" + name + "_" + f.account
		testutil.LeasedTunnel{ID: id, Host: "rc-" + name + "-" + strings.ReplaceAll(f.account, "_", "-") + ".tunnels.example.test", Account: f.account, Machine: machine, AccessMode: "private", Ready: true}.Insert(t, f.store.SQL())
		t.Cleanup(func() { _, _ = f.store.SQL().Exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, id) })
		return id
	}
	mine, foreign, late := tunnel("mine", f.web), tunnel("foreign", other), tunnel("late", f.web)
	people := func(id string) []string {
		return f.strings(`SELECT p.audience||' '||array_to_string(p.allowed_emails,' ') FROM paperboat.browser_viewer_policies p WHERE p.resource_id=$1`, id)
	}
	entry := created.Recipe.Tunnels[0].Key()
	for name, link := range map[string][3]string{
		"another machine's tunnel":            {f.web, foreign, entry},
		"a machine that is not the recipe's":  {other, foreign, entry},
		"an entry the recipe does not have":   {f.web, mine, recipe.Tunnel{Target: "9000", Access: "private"}.Key()},
		"a tunnel that does not exist at all": {f.web, "tun_none", entry},
	} {
		if err := f.service.LinkTunnel(f.ctx, created.ID, link[0], link[1], link[2]); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(people(mine))+len(people(foreign)) != 0 {
		t.Fatal("a refused machine let somebody in")
	}
	if err := f.service.LinkTunnel(f.ctx, created.ID, f.web, mine, entry); err != nil {
		t.Fatal(err)
	}
	if got := people(mine); !slices.Equal(got, []string{"specific_emails ana@example.test ben@example.test"}) {
		t.Fatalf("people %v", got)
	}
	f.update("ci", `{"tunnels": [{"target": "3000", "allow": ["ben@example.test"]}]}`)
	if got := people(mine); !slices.Equal(got, []string{"specific_emails ben@example.test"}) {
		t.Fatalf("people after the edit %v", got)
	}
	// The machine asks again, and with the list it was made with gone it still gets the stored one only.
	if err := f.service.LinkTunnel(f.ctx, created.ID, f.web, late, entry); err != nil {
		t.Fatal(err)
	}
	if got := people(late); !slices.Equal(got, []string{"specific_emails ben@example.test"}) {
		t.Fatalf("people of a tunnel made later %v", got)
	}
	// The entry is gone, so its people are, before the machine deletes the tunnel.
	f.update("ci", `{"tunnels": [{"target": "4000", "allow": ["ben@example.test"]}]}`)
	if got := append(people(mine), people(late)...); !slices.Equal(got, []string{"owner ", "owner "}) {
		t.Fatalf("people of a tunnel the recipe dropped %v", got)
	}
}
