package recipes

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

func (f *fixture) strings(query string, args ...any) []string {
	f.t.Helper()
	rows, err := f.store.SQL().QueryContext(f.ctx, query, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, strings.TrimPrefix(s, "tag:"))
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) recipe(name, source string) Recipe {
	f.t.Helper()
	tok := f.token()
	created, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: name, Source: source, TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey()})
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`INSERT INTO paperboat.recipe_machines(machine_id,recipe_id) VALUES($1,$2)`, f.web, created.ID)
	return created
}

func (f *fixture) update(name, source string) {
	f.t.Helper()
	if _, _, err := f.service.Update(f.ctx, f.account, f.personal, Input{Name: name, Source: source}); err != nil {
		f.t.Fatal(err)
	}
}

// Changed tags reach the recipe's machines with the edit, both ways and as one logged version of the policy. A tag somebody
// else gave stays.
func TestEditedRecipeChangesItsMachinesTags(t *testing.T) {
	f := newFixture(t)
	f.recipe("ci", `{"tags": ["ci", "old"]}`)
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		return teams.SetRecipeMachineTagsTx(ctx, tx, teams.Workspace{Owner: f.account}, f.account, "ci", f.web, []string{"ci", "old", "by-hand"})
	}); err != nil {
		t.Fatal(err)
	}
	tags := func() []string {
		return f.strings(`SELECT t.tag FROM paperboat.workspace_policy_tags t JOIN paperboat.workspace_policies p ON p.id=t.policy_id WHERE p.owner_account=$1 AND t.machine_id=$2 ORDER BY t.tag`, f.account, f.web)
	}
	versions := func() []string {
		return f.strings(`SELECT v.message FROM paperboat.workspace_policy_versions v JOIN paperboat.workspace_policies p ON p.id=v.policy_id WHERE p.owner_account=$1 ORDER BY v.version`, f.account)
	}
	before := versions()
	f.update("ci", `{"tags": ["ci", "new"]}`)
	if got := tags(); !slices.Equal(got, []string{"by-hand", "ci", "new"}) {
		t.Fatalf("tags after the edit: %v", got)
	}
	if after := versions(); len(after) != len(before)+1 || after[len(after)-1] != "Tags of web set by recipe ci" {
		t.Fatalf("policy versions %v, then %v", before, after)
	}
	if logged := f.strings(`SELECT metadata->>'recipe' FROM paperboat.audit_events WHERE event_type='policy.updated' AND actor_user_id=$1 ORDER BY created_at DESC LIMIT 1`, f.account); !slices.Equal(logged, []string{"ci"}) {
		t.Fatalf("activity names %v", logged)
	}
	// Another edit leaves the policy alone.
	f.update("ci", `{"tags": ["ci", "new"], "max_machines": 3}`)
	if after := versions(); len(after) != len(before)+1 {
		t.Fatalf("an edit without tags made a policy version: %v", after)
	}
	f.update("ci", `{}`)
	if got := tags(); !slices.Equal(got, []string{"by-hand"}) {
		t.Fatalf("tags after the recipe dropped its own: %v", got)
	}
}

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
