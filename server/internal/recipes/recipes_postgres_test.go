package recipes

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

type fixture struct {
	t        *testing.T
	ctx      context.Context
	store    *db.DB
	service  *Service
	device   *auth.DeviceService
	account  string
	web      string
	mu       sync.Mutex
	removed  []string
	personal workspace.Scope
}

func newFixture(t *testing.T) *fixture {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.SetEncryptionKey("test-encryption-key")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(time.Now().UTC().Format("150405.000000000"), ".", "")
	f := &fixture{t: t, ctx: ctx, store: store, account: "rc_" + s, web: "mrcweb_" + s, personal: workspace.Scope{ID: "personal"}}
	f.service = New(store, audit.NewWriter(store), func(_ context.Context, account, machine string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.removed = append(f.removed, account+"/"+machine)
		return nil
	})
	f.device = auth.NewDeviceService(store, audit.NewWriter(store), config.Default().CLIAuth, []string{"recipe-test-token-hash-key"})
	f.device.ConfigureAuthorizationEncryptionKey("recipe-test-recovery-key")
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, f.account)
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,last_seen_at)
	 VALUES($1,$2,$1,'web','linux','amd64','/w','online','occupied',true,now())`, f.web, f.account)
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		for _, q := range []string{
			`DELETE FROM paperboat.cli_client_sessions WHERE user_id=$1`,
			`DELETE FROM paperboat.recipe_machines WHERE recipe_id IN (SELECT id FROM paperboat.recipes WHERE account_id=$1)`,
			`DELETE FROM paperboat.recipes WHERE account_id=$1`,
			`DELETE FROM paperboat.environment_named_vaults WHERE owner_account=$1`,
			`DELETE FROM paperboat.user_machines WHERE user_id=$1`,
			`DELETE FROM paperboat.workspace_policies WHERE owner_account=$1`,
			`DELETE FROM paperboat.users WHERE id=$1`,
		} {
			_, _ = store.SQL().ExecContext(c, q, f.account)
		}
	})
	return f
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(f.ctx, q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) token() recipe.Token {
	f.t.Helper()
	tok, err := recipe.NewToken("")
	if err != nil {
		f.t.Fatal(err)
	}
	return tok
}

func (f *fixture) session(tok recipe.Token) (auth.RecipeSession, error) {
	return f.device.StartRecipeSession(f.ctx, auth.RecipeSessionRequest{TokenID: tok.ID, Auth: tok.Auth(), Label: "runner", DeviceType: "container", OS: "linux"})
}

func refusal(t *testing.T, err error, code string) {
	t.Helper()
	var r *auth.RecipeRefusal
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func TestRecipeLifecycle(t *testing.T) {
	f := newFixture(t)
	ci := "// CI\n{\"tags\": [\"ci\"], \"max_machines\": 1, \"remove_after_offline\": \"10m\", \"reach\": [{\"dst\": [\"machine:web\"], \"allow\": [\"exec\"]}]}\n"
	// An agent recipe may reach tag:ci before any machine carries it (the CI recipe comes later).
	agent := f.token()
	if _, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "agent", Source: "{\"max_machines\": 1, \"reach\": [{\"dst\": [\"tag:ci\"], \"allow\": [\"exec\"]}]}", TokenID: agent.ID, Auth: agent.Auth(), PublicKey: agent.PublicKey()}); err != nil {
		t.Fatalf("reach to a tag no machine carries yet: %v", err)
	}
	tok := f.token()
	created, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "ci", Source: ci, TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	if created.Revision != 1 || created.Recipe.MaxMachines != 1 || !strings.Contains(created.Source, "// CI") || created.ExpiresAt.Sub(created.CreatedAt) != 90*24*time.Hour { // the recipe default expiry ("90d", shared/recipe validate.go)
		t.Fatalf("created %+v", created)
	}
	// People type keys into recipes: the database holds the file encrypted only, also one written before it was sealed.
	stored := func() (row, repository string) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT r::text, config_repository FROM recipes r WHERE id=$1`, created.ID).Scan(&row, &repository); err != nil {
			t.Fatal(err)
		}
		return row, repository
	}
	if row, _ := stored(); strings.Contains(row, "// CI") || strings.Contains(row, "machine:web") {
		t.Fatalf("the row holds the recipe's file: %s", row)
	}
	sealedNow := func() (sealed []byte) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT sealed FROM recipes WHERE id=$1`, created.ID).Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	asCreated := sealedNow()
	f.exec(`UPDATE recipes SET sealed=NULL, source=$2, canonical='{"tags":["old-row"],"config":{"repository":"dotfiles"}}' WHERE id=$1`, created.ID, "// old row")
	for range 2 { // a repeat changes nothing
		if err := db.SealPlainRows(f.ctx, f.store); err != nil {
			t.Fatal(err)
		}
	}
	if row, repository := stored(); strings.Contains(row, "old row") || strings.Contains(row, "old-row") || repository != "dotfiles" {
		t.Fatalf("the old row kept its file (repository %q): %s", repository, row)
	}
	if source, canonical, err := f.store.UnsealRecipe(sealedNow(), "", nil); err != nil || source != "// old row" || !strings.Contains(string(canonical), "old-row") {
		t.Fatalf("the old row opens as %q %s (%v)", source, canonical, err)
	}
	f.exec(`UPDATE recipes SET sealed=$2, config_repository='' WHERE id=$1`, created.ID, asCreated)
	// A lost response retried with the same token returns the same recipe; another token is a name clash.
	if again, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "ci", Source: ci, TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey()}); err != nil || again.ID != created.ID {
		t.Fatalf("retry: %v", err)
	}
	other := f.token()
	if _, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "ci", Source: ci, TokenID: other.ID, Auth: other.Auth(), PublicKey: other.PublicKey()}); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate name: %v", err)
	}
	var file *FileError
	if _, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "bad", Source: "{\"tag\": [\"x\"]}", TokenID: other.ID, Auth: other.Auth(), PublicKey: other.PublicKey()}); !errors.As(err, &file) || !strings.Contains(err.Error(), `Did you mean "tags"?`) {
		t.Fatalf("file error: %v", err)
	}
	var reach *ReachError
	if _, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "agent", Source: "{\"reach\": [{\"dst\": [\"machine:nope\"], \"allow\": [\"exec\"]}]}", TokenID: other.ID, Auth: other.Auth(), PublicKey: other.PublicKey()}); !errors.As(err, &reach) {
		t.Fatalf("unknown reach target: %v", err)
	}

	// Pairing: a wrong auth is invalid, the right one is a session of the creator carrying the recipe.
	refusal(t, func() error { _, err := f.session(other); return err }(), "recipe_invalid")
	s, err := f.session(tok)
	// AccountID is the recipe's account, the owner of every machine enrolled from it: an elevated recipe install pins
	// it against the managed SSH CA set's owner_account_id.
	if err != nil || s.RecipeID != created.ID || s.Revision != 1 || s.AccountID != f.account {
		t.Fatalf("session: %+v %v", s, err)
	}
	var recipeID string
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT recipe_id FROM paperboat.cli_client_sessions WHERE id=$1`, s.Tokens.CLIClientSessionID).Scan(&recipeID); err != nil || recipeID != created.ID {
		t.Fatalf("session recipe %q %v", recipeID, err)
	}
	// max_machines counts live machines of the recipe.
	f.exec(`INSERT INTO paperboat.recipe_machines(machine_id,recipe_id) VALUES($1,$2)`, f.web, created.ID)
	refusal(t, func() error { _, err := f.session(tok); return err }(), "recipe_full")

	// Update raises the revision, keeps the token and tells the recipe's machines at once.
	moved := f.topicWatch(f.web)
	before, after, err := f.service.Update(f.ctx, f.account, f.personal, Input{Name: "ci", Source: strings.Replace(ci, "\"max_machines\": 1", "\"max_machines\": 5", 1)})
	if err != nil || before.Revision != 1 || after.Revision != 2 || after.TokenID != created.TokenID || after.MaxMachines != 5 {
		t.Fatalf("update: %+v %v", after, err)
	}
	moved()
	// The same file again is no new revision (F26-01 device check: "unchanged (revision 3)").
	if same, again, err := f.service.Update(f.ctx, f.account, f.personal, Input{Name: "ci", Source: strings.Replace(ci, "\"max_machines\": 1", "\"max_machines\": 5", 1)}); err != nil || same.Revision != 2 || again.Revision != 2 {
		t.Fatalf("unchanged update: %d -> %d %v", same.Revision, again.Revision, err)
	}

	// A machine reports what it applied with its own key, which show returns for rotate to seal to.
	machineKey := f.token().PublicKey()
	if err := f.service.RecordApply(f.ctx, created.ID, f.web, 2, map[string]any{"tunnel": map[string]any{"ok": true}}, machineKey); err != nil {
		t.Fatal(err)
	}
	if _, ms, err := f.service.Get(f.ctx, f.account, f.personal, "ci"); err != nil || len(ms) != 1 || string(ms[0].PublicKey) != string(machineKey) || ms[0].AppliedRevision != 2 {
		t.Fatalf("machine key: %+v %v", ms, err)
	}
	if err := f.service.RecordApply(f.ctx, created.ID, f.web, 2, nil, []byte("short")); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("short machine key: %v", err)
	}
	// Rotate needs the shown code; the old token is then "replaced", the new one pairs.
	next := recipe.Token{ID: tok.ID, Secret: f.token().Secret}
	var confirm *ConfirmError
	if _, err := f.service.Rotate(f.ctx, f.account, f.personal, "ci", next.Auth(), next.PublicKey(), nil, nil, ""); !errors.As(err, &confirm) || len(confirm.Impact.Machines) != 1 {
		t.Fatalf("rotate without code: %v", err)
	}
	if _, err := f.service.Rotate(f.ctx, f.account, f.personal, "ci", next.Auth(), next.PublicKey(), nil, []MachineKey{{MachineID: f.web, Sealed: []byte("sealed")}}, confirm.Code); err != nil {
		t.Fatal(err)
	}
	refusal(t, func() error { _, err := f.session(tok); return err }(), "recipe_replaced")
	paired, err := f.session(next)
	if err != nil {
		t.Fatalf("new token: %v", err)
	}
	if state, err := f.service.MachineRecipe(f.ctx, created.ID, f.web); err != nil || string(state.MachineKey) != "sealed" || state.Revision != 2 {
		t.Fatalf("machine recipe: %+v %v", state, err)
	}
	f.exec(`UPDATE paperboat.recipes SET created_at=now()-interval '2 hours', expires_at=now()-interval '1 minute' WHERE id=$1`, created.ID)
	refusal(t, func() error { _, err := f.session(next); return err }(), "recipe_expired")

	// Revoke: code, sessions end, machines removed.
	if _, _, err := f.service.Revoke(f.ctx, f.account, f.personal, "ci", "wrong"); !errors.As(err, &confirm) {
		t.Fatalf("revoke without code: %v", err)
	}
	if _, impact, err := f.service.Revoke(f.ctx, f.account, f.personal, "ci", confirm.Code); err != nil || len(impact.Machines) != 1 {
		t.Fatalf("revoke: %v", err)
	}
	var live int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.cli_client_sessions WHERE recipe_id=$1 AND state='active'`, created.ID).Scan(&live); err != nil || live != 0 {
		t.Fatalf("sessions after revoke: %d %v", live, err)
	}
	if len(f.removed) != 1 || f.removed[0] != f.account+"/"+f.web {
		t.Fatalf("removed %v", f.removed)
	}
	// The revoked recipe session's refresh is told it is final (invalid_grant), so the machine drops the
	// recipe's vault ENV at once instead of after the client's 2-minute 401 confirmation (P-21).
	var device *auth.DeviceError
	if _, err := f.device.Refresh(f.ctx, paired.Tokens.RefreshToken, strings.Repeat("ab", 32)); !errors.As(err, &device) || device.Code != "invalid_grant" {
		t.Fatalf("refresh of a revoked recipe session: %v", err)
	}
	if _, _, err := f.service.List(f.ctx, f.account, f.personal, 200, 0); err != nil {
		t.Fatal(err)
	}
}

func TestRecipeVaults(t *testing.T) {
	f := newFixture(t)
	wraps := []Wrap{{Kind: "account", ID: f.account, Wrapped: []byte("member-wrap")}}
	if _, err := f.service.CreateVault(f.ctx, f.account, f.personal, "canary-env", wraps); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.PutValues(f.ctx, f.account, f.personal, "canary-env", 0, 1, []byte("values-1")); err != nil {
		t.Fatal(err)
	}
	tok := f.token()
	var name *NameError
	_, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "ci", Source: "{\"env\": {\"vaults\": [\"canary\"]}}", TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey()})
	if !errors.As(err, &name) || name.Suggestion != "canary-env" {
		t.Fatalf("unknown vault: %v", err)
	}
	var missing *WrapMissingError
	if _, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "ci", Source: "{\"env\": {\"vaults\": [\"canary-env\"]}}", TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey()}); !errors.As(err, &missing) {
		t.Fatalf("no wrap: %v", err)
	}
	created, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "ci", Source: "{\"env\": {\"vaults\": [\"canary-env\"]}}", TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey(),
		Wraps: []VaultWrap{{Vault: "canary-env", Wrapped: []byte("recipe-wrap")}}})
	if err != nil {
		t.Fatal(err)
	}
	// A value change moves the recipe topic of the machines that read the vault.
	f.exec(`INSERT INTO paperboat.recipe_machines(machine_id,recipe_id) VALUES($1,$2)`, f.web, created.ID)
	moved := f.topicWatch(f.web)
	if _, err := f.service.PutValues(f.ctx, f.account, f.personal, "canary-env", 1, 1, []byte("values-1b")); err != nil {
		t.Fatal(err)
	}
	moved()
	var changes int
	if err := f.service.db.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='vault.values_changed'
 AND activity_workspace_id='personal:'||$1 AND activity_target_name='canary-env'`, f.account).Scan(&changes); err != nil || changes != 2 {
		t.Fatalf("vault changes in the activity log: %d %v", changes, err)
	}
	// The recipe and the vault are the person's: each event of theirs is in that log, and there only.
	var logged, elsewhere int
	if err := f.service.db.SQL().QueryRowContext(f.ctx, `SELECT count(DISTINCT resource_type),count(*) FILTER (WHERE activity_workspace_id IS DISTINCT FROM 'personal:'||$1)
 FROM paperboat.audit_events WHERE actor_user_id=$1 AND resource_type IN ('recipe','environment_vault')`, f.account).Scan(&logged, &elsewhere); err != nil || logged != 2 || elsewhere != 0 {
		t.Fatalf("kinds logged %d, events outside the person's log %d (%v)", logged, elsewhere, err)
	}
	// The machine reads the vault with nobody online.
	state, err := f.service.MachineRecipe(f.ctx, created.ID, "")
	if err != nil || len(state.Vaults) != 1 || string(state.Vaults[0].Envelope) != "values-1b" || string(state.Vaults[0].Wrapped) != "recipe-wrap" {
		t.Fatalf("machine vaults: %+v %v", state, err)
	}
	if err := f.service.DeleteVault(f.ctx, f.account, f.personal, "canary-env"); !errors.Is(err, ErrVaultInUse) {
		t.Fatalf("delete in use: %v", err)
	}
	// Revoking the recipe drops its wrap; the vault keeps its key and members keep writing (user rule:
	// removing one recipe never affects anyone else).
	var confirm *ConfirmError
	_, _, err = f.service.Revoke(f.ctx, f.account, f.personal, "ci", "")
	if !errors.As(err, &confirm) {
		t.Fatal(err)
	}
	if _, _, err := f.service.Revoke(f.ctx, f.account, f.personal, "ci", confirm.Code); err != nil {
		t.Fatal(err)
	}
	if v, err := f.service.GetVault(f.ctx, f.account, f.personal, "canary-env"); err != nil || len(v.Recipes) != 0 || v.KeyEpoch != 1 {
		t.Fatalf("after revoke: %+v %v", v, err)
	}
	if _, err := f.service.Rekey(f.ctx, f.account, f.personal, "canary-env", 2, []byte("values-2"), wraps, nil); !errors.Is(err, ErrVaultStale) {
		t.Fatalf("stale rekey: %v", err)
	}
	v, err := f.service.Rekey(f.ctx, f.account, f.personal, "canary-env", 1, []byte("values-2"), wraps, nil)
	if err != nil || v.KeyEpoch != 2 || len(v.Recipes) != 0 || string(v.Wraps[0].Wrapped) != "member-wrap" {
		t.Fatalf("rekey: %+v %v", v, err)
	}
	if err := f.service.DeleteVault(f.ctx, f.account, f.personal, "canary-env"); err != nil {
		t.Fatal(err)
	}
}

func TestCollectMachines(t *testing.T) {
	f := newFixture(t)
	tok := f.token()
	created, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "ci", Source: "{\"remove_after_offline\": \"10m\"}", TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	gone := "mrcgone_" + f.account
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,last_seen_at)
	 VALUES($1,$2,$1,'gone','linux','amd64','/w','offline','occupied',false,now()-interval '20 minutes')`, gone, f.account)
	f.exec(`INSERT INTO paperboat.recipe_machines(machine_id,recipe_id) VALUES($1,$3),($2,$3)`, f.web, gone, created.ID)
	if err := f.service.CollectMachines(f.ctx); err != nil {
		t.Fatal(err)
	}
	// The online machine (a live session) stays; the one offline for longer than 10m goes.
	if len(f.removed) != 1 || f.removed[0] != f.account+"/"+gone {
		t.Fatalf("removed %v", f.removed)
	}
	var scheduled bool
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT offline_remove_at IS NOT NULL FROM paperboat.recipe_machines WHERE machine_id=$1`, f.web).Scan(&scheduled); err != nil || scheduled {
		t.Fatalf("an online machine was scheduled for removal: %v", err)
	}
	// machine_lifetime removes a machine even while it is online.
	f.exec(`UPDATE paperboat.recipe_machines SET remove_at=now()-interval '1 second' WHERE machine_id=$1`, f.web)
	if err := f.service.CollectMachines(f.ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.removed) != 3 || f.removed[2] != f.account+"/"+f.web {
		t.Fatalf("lifetime removal: %v", f.removed)
	}

	// Clear the earlier personal recipe rows since the fake remove callback does not delete them.
	f.exec(`DELETE FROM paperboat.recipe_machines WHERE machine_id IN ($1,$2)`, f.web, gone)
	// Team recipe machine owned by Personal (shared into teamA and teamB): expiry removes it from teamA only.
	teamA, teamB := "rcpa-"+f.account[3:], "rcpb-"+f.account[3:]
	shared := "mrcshared_" + f.account
	teamOwned := "mrcteam_" + f.account
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$3,1),($2,$3,1)`, teamA, teamB, f.account)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$3,1,'admin',true),($2,$3,1,'admin',true)`, teamA, teamB, f.account)
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,last_seen_at)
	 VALUES($1,$2,$1,'shared','linux','amd64','/w','online','occupied',true,now())`, shared, f.account)
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,last_seen_at,owner_team_id)
	 VALUES($1,$2,$1,'team-only','linux','amd64','/w','online','occupied',true,now(),$3)`, teamOwned, f.account, teamA)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$3,$4,true),($2,'machine',$3,$4,true),($1,'machine',$5,$4,true)`, teamA, teamB, shared, f.account, teamOwned)
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM paperboat.team_resource_bindings WHERE team_id IN ($1,$2)`,
			`DELETE FROM paperboat.recipes WHERE team_id IN ($1,$2)`,
			`DELETE FROM paperboat.team_members WHERE team_id IN ($1,$2)`,
			`DELETE FROM paperboat.teams WHERE team_id IN ($1,$2)`,
		} {
			_, _ = f.store.SQL().ExecContext(context.Background(), q, teamA, teamB)
		}
	})
	teamTok := f.token()
	teamRecipe, err := f.service.Create(f.ctx, f.account, workspace.Scope{ID: teamA, TeamID: teamA}, Input{Name: "team-ci", Source: "{}", TokenID: teamTok.ID, Auth: teamTok.Auth(), PublicKey: teamTok.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO paperboat.recipe_machines(machine_id,recipe_id,remove_at) VALUES($1,$3,now()-interval '1 second'),($2,$3,now()-interval '1 second')`, shared, teamOwned, teamRecipe.ID)
	before := len(f.removed)
	if err := f.service.CollectMachines(f.ctx); err != nil {
		t.Fatal(err)
	}
	var activeA, activeB bool
	var rmCount int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT active FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_id=$2`, teamA, shared).Scan(&activeA); err != nil || activeA {
		t.Fatalf("shared machine stayed in teamA: active=%t err=%v", activeA, err)
	}
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT active FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_id=$2`, teamB, shared).Scan(&activeB); err != nil || !activeB {
		t.Fatalf("shared machine left teamB: active=%t err=%v", activeB, err)
	}
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.recipe_machines WHERE machine_id=$1`, shared).Scan(&rmCount); err != nil || rmCount != 0 {
		t.Fatalf("recipe_machines left for shared machine: %d %v", rmCount, err)
	}
	// Only teamOwned (owned by teamA alone) goes to s.remove.
	if len(f.removed) != before+1 || f.removed[before] != f.account+"/"+teamOwned {
		t.Fatalf("removed after team recipe expiry: %v (want only %s/%s)", f.removed[before:], f.account, teamOwned)
	}
}

// topicWatch reads machine's recipe topic generation now; the returned check fails unless it moved.
func (f *fixture) topicWatch(machine string) func() {
	f.t.Helper()
	read := func() int64 {
		var g int64
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='recipe'),0)`, machine).Scan(&g); err != nil {
			f.t.Fatal(err)
		}
		return g
	}
	before := read()
	return func() {
		f.t.Helper()
		if after := read(); after <= before {
			f.t.Fatalf("recipe topic of %s did not move (%d -> %d)", machine, before, after)
		}
	}
}

// A recipe machine may read the config repository its recipe's [config] names (by display name or short
// name) and no other; a revoked recipe reads none (F26-05 device check: config sync apply was refused).
func TestRecipeReadsOnlyItsConfigRepository(t *testing.T) {
	f := newFixture(t)
	for id, name := range map[string]string{"cfgrepo_a_" + f.account: "octo/dotfiles", "cfgrepo_b_" + f.account: "octo/other"} {
		f.exec(`INSERT INTO paperboat.control_config_repositories(id,owner_user_id,provider,external_ref,display_name) VALUES($1,$2,'git',$1,$3)`, id, f.account, name)
	}
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_config_repositories WHERE owner_user_id=$1`, f.account)
	})
	tok := f.token()
	created, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "cfg", Source: "{\"config\": {\"repository\": \"dotfiles\"}}", TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	for repository, want := range map[string]bool{"cfgrepo_a_" + f.account: true, "cfgrepo_b_" + f.account: false, "cfgrepo_missing": false} {
		if got, err := f.service.ReadsRepository(f.ctx, created.ID, repository); err != nil || got != want {
			t.Fatalf("%s: reads=%v err=%v", repository, got, err)
		}
	}
	f.exec(`UPDATE paperboat.recipes SET revoked_at=now(), revoked_by=account_id WHERE id=$1`, created.ID)
	if got, err := f.service.ReadsRepository(f.ctx, created.ID, "cfgrepo_a_"+f.account); err != nil || got {
		t.Fatalf("revoked recipe reads=%v err=%v", got, err)
	}
}

// A recipe names machines, tags and access: a plain team member gets only the ones they created.
func TestTeamRecipesAreForWhoReadsThePolicy(t *testing.T) {
	f := newFixture(t)
	team, plain := "rct-"+f.account[3:], "rcp_"+f.account[3:]
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, plain)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.account)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, f.account, plain)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM paperboat.recipes WHERE team_id=$1`, `DELETE FROM paperboat.team_members WHERE team_id=$1`, `DELETE FROM paperboat.teams WHERE team_id=$1`} {
			_, _ = f.store.SQL().Exec(q, team)
		}
		_, _ = f.store.SQL().Exec(`DELETE FROM paperboat.users WHERE id=$1`, plain)
	})
	ws := workspace.Scope{ID: team, TeamID: team}
	tok := f.token()
	if _, err := f.service.Create(f.ctx, f.account, ws, Input{Name: "ci", Source: "{}", TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey()}); err != nil {
		t.Fatal(err)
	}
	if all, _, err := f.service.List(f.ctx, f.account, ws, 200, 0); err != nil || len(all) != 1 {
		t.Fatalf("the owner lists %d %v", len(all), err)
	}
	if own, _, err := f.service.List(f.ctx, plain, ws, 200, 0); err != nil || len(own) != 0 {
		t.Fatalf("a member lists %d recipes %v", len(own), err)
	}
	if _, _, err := f.service.Get(f.ctx, plain, ws, "ci"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a member reads another's recipe: %v", err)
	}
}
