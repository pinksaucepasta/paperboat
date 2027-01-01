package recipes

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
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
	target := "127.0.0.1:3000"
	tunnel := func(name, machine string) string {
		id := "tun_rc_" + name + "_" + f.account
		testutil.LeasedTunnel{ID: id, Host: "rc-" + name + "-" + strings.ReplaceAll(f.account, "_", "-") + ".tunnels.example.test", Account: f.account, Machine: machine, Target: target, AccessMode: "private", Ready: true}.Insert(t, f.store.SQL())
		t.Cleanup(func() { _, _ = f.store.SQL().Exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, id) })
		return id
	}
	mine, foreign, late := tunnel("mine", f.web), tunnel("foreign", other), tunnel("late", f.web)
	target = "127.0.0.1:9000"
	elsewhere := tunnel("elsewhere", f.web)
	people := func(id string) []string {
		return f.strings(`SELECT p.audience||' '||array_to_string(p.allowed_emails,' ') FROM paperboat.browser_viewer_policies p WHERE p.resource_id=$1`, id)
	}
	entry := created.Recipe.Tunnels[0].Key()
	for name, link := range map[string][3]string{
		"another machine's tunnel":            {f.web, foreign, entry},
		"a machine that is not the recipe's":  {other, foreign, entry},
		"a tunnel to something else":          {f.web, elsewhere, entry},
		"an entry the recipe does not have":   {f.web, mine, recipe.Tunnel{Target: "9000", Access: "private"}.Key()},
		"a tunnel that does not exist at all": {f.web, "tun_none", entry},
	} {
		if err := f.service.LinkTunnel(f.ctx, created.ID, link[0], link[1], link[2]); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(people(mine))+len(people(foreign))+len(people(elsewhere)) != 0 {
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

// A tunnel made after an edit gets its people on the right of whoever edited them, not on the right of the recipe's creator.
func TestRecipeTunnelPeopleNeedTheEditorsRight(t *testing.T) {
	f := newFixture(t)
	created := f.recipe("ci", `{"tunnels": [{"target": "3000", "allow": ["ana@example.test"]}, {"target": "4000", "allow": ["ana@example.test"]}]}`)
	entry := created.Recipe.Tunnels[0].Key()
	chose := func(want string) {
		t.Helper()
		if by := f.strings(`SELECT coalesce(people_by->>$2::text,'') FROM paperboat.recipes WHERE id=$1`, created.ID, entry); !slices.Equal(by, []string{want}) {
			t.Fatalf("the people are on the right of %v, want %q", by, want)
		}
	}
	chose("")
	f.update("ci", `{"tunnels": [{"target": "3000", "allow": ["ben@example.test"]}, {"target": "4000", "allow": ["ana@example.test"]}]}`)
	chose(f.account)
	f.exec(`UPDATE paperboat.recipes SET people_by=jsonb_build_object($2::text,'somebody_without_the_right') WHERE id=$1`, created.ID, entry)
	// Somebody else's edit of another tunnel does not vouch for this one.
	f.update("ci", `{"tunnels": [{"target": "3000", "allow": ["ben@example.test"]}, {"target": "4000", "allow": ["ben@example.test"]}]}`)
	chose("somebody_without_the_right")
	id := "tun_rc_right_" + f.account
	testutil.LeasedTunnel{ID: id, Host: "rc-right-" + strings.ReplaceAll(f.account, "_", "-") + ".tunnels.example.test", Account: f.account, Machine: f.web, AccessMode: "private", Ready: true}.Insert(t, f.store.SQL())
	t.Cleanup(func() { _, _ = f.store.SQL().Exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, id) })
	if err := f.service.LinkTunnel(f.ctx, created.ID, f.web, id, entry); !errors.Is(err, browseraccess.ErrNotAuthorized) {
		t.Fatalf("people chosen without the right got in: %v", err)
	}
	if got := f.strings(`SELECT audience FROM paperboat.browser_viewer_policies WHERE resource_id=$1`, id); len(got) != 0 {
		t.Fatalf("a list was saved: %v", got)
	}
}
