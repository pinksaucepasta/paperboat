package recipes

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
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
