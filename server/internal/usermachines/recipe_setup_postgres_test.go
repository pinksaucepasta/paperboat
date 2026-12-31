package usermachines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// P06-B review B2: a recipe session made any existing machine of the account a recipe machine with only the
// machine's public identity key (no consent from the machine; the root check runs on the client only). A recipe
// install now only adds new machines: an existing machine is set up again only by the session already bound to
// it, and a session bound to a machine sets up no other. Sessions here are real: started from the recipe token
// and authenticated per request, so the session's machine is the one the real bind stored.
func TestRecipeSessionCannotAdoptAnExistingMachine(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	userID := "usr_recipe_adopt_" + suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+suffix, "recipe-adopt-"+suffix+"@example.test"); err != nil {
		t.Fatal(err)
	}
	writer := audit.NewWriter(store)
	service := New(store, writer, Policy{PairingLifetime: 10 * time.Minute, AllowedPlatforms: []string{"linux"}}, testSeatAuthorizer{})
	service.ConfigureInstallationEncryption("recipe-adopt-key")
	service.ConfigureMachineControl(nil, "https://api.paperboat.test")
	if err := service.ConfigureRuntimeRoute("runtime.example.test", 38080); err != nil {
		t.Fatal(err)
	}
	device := auth.NewDeviceService(store, writer, config.Default().CLIAuth, []string{"recipe-adopt-hash-key"})
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		for _, q := range []string{
			`DELETE FROM paperboat.recipe_machines WHERE recipe_id IN (SELECT id FROM paperboat.recipes WHERE account_id=$1)`,
			`UPDATE paperboat.cli_client_sessions SET recipe_id=NULL WHERE user_id=$1`,
			`DELETE FROM paperboat.recipes WHERE account_id=$1`,
			`DELETE FROM paperboat.user_machines WHERE user_id=$1`,
		} {
			_, _ = store.SQL().ExecContext(c, q, userID)
		}
	})
	newRecipe := func(name string) (string, recipe.Token) {
		t.Helper()
		tok, err := recipe.NewToken("")
		if err != nil {
			t.Fatal(err)
		}
		id := "rcp_adopt_" + name + "_" + suffix
		store.SetEncryptionKey("test-encryption-key")
		sealed, err := store.SealRecipe("", []byte(`{"expires":"90d"}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.recipes(id,token_id,account_id,name,sealed,auth_hash,expires_at) VALUES($1,$2,$3,$4,$5,$6,now()+interval '1 hour')`, id, tok.ID, userID, "adopt-"+name, sealed, recipe.AuthHash(tok.Auth())); err != nil {
			t.Fatal(err)
		}
		return id, tok
	}
	// session starts a session from the recipe token, as pb pair does; request authenticates its access token
	// for one request, as the API does, so the context carries the machine the session is bound to now.
	type session struct{ access string }
	start := func(tok recipe.Token) session {
		t.Helper()
		started, err := device.StartRecipeSession(ctx, auth.RecipeSessionRequest{TokenID: tok.ID, Auth: tok.Auth(), Label: "runner", DeviceType: "container", OS: "linux"})
		if err != nil {
			t.Fatal(err)
		}
		return session{access: started.Tokens.AccessToken}
	}
	setup := func(s *session, alias, key string) (UserMachine, error) {
		t.Helper()
		requestCtx, sessionID := ctx, ""
		if s != nil {
			p, err := device.Authenticate(ctx, s.access)
			if err != nil {
				t.Fatal(err)
			}
			requestCtx, sessionID = auth.WithRecipe(ctx, p.RecipeID, p.MachineID), p.SessionID
		}
		return service.Setup(requestCtx, userID, SetupInput{Alias: alias, Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"dev-aaaaaaaa"}`), CLIClientSessionID: sessionID})
	}
	recipeOf := func(machineID string) string {
		t.Helper()
		var id string
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT recipe_id FROM paperboat.recipe_machines WHERE machine_id=$1),'')`, machineID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	boundTo := func(s session) string {
		t.Helper()
		p, err := device.Authenticate(ctx, s.access)
		if err != nil {
			t.Fatal(err)
		}
		return p.MachineID
	}
	recipeID, tok := newRecipe("one")
	_, otherTok := newRecipe("two")

	// A machine the user paired normally: no recipe session takes it, and the user's own setup is unchanged.
	plainKey := newIntegrationPublicIdentityKey(t)
	plain, err := setup(nil, "plain", plainKey)
	if err != nil {
		t.Fatal(err)
	}
	unbound := start(tok)
	if _, err := setup(&unbound, "plain", plainKey); !errors.Is(err, ErrRecipeMachineExists) {
		t.Fatalf("a recipe session set up an existing machine with only its public key: %v", err)
	}
	if got := recipeOf(plain.ID); got != "" || boundTo(unbound) != "" {
		t.Fatalf("refused setup changed state: recipe %q, session bound to %q", got, boundTo(unbound))
	}
	if _, err := setup(nil, "plain", plainKey); err != nil {
		t.Fatalf("the user's own setup of the machine: %v", err)
	}
	// A wrong platform on someone else's machine is the same refusal, not a hint about the machine.
	if _, err := service.Setup(auth.WithRecipe(ctx, recipeID, ""), userID, SetupInput{Alias: "plain", Platform: "linux", Architecture: "arm64", WorkspaceRoot: "/elsewhere", PublicIdentityKey: plainKey, RuntimeVersions: json.RawMessage(`{}`)}); !errors.Is(err, ErrRecipeMachineExists) {
		t.Fatalf("mismatched setup of a foreign machine: %v, want ErrRecipeMachineExists", err)
	}

	// A new machine pairs from the recipe; the bound session's retry works.
	bKey := newIntegrationPublicIdentityKey(t)
	first := start(tok)
	b, err := setup(&first, "machine-b", bKey)
	if err != nil || recipeOf(b.ID) != recipeID || boundTo(first) != b.ID {
		t.Fatalf("new recipe machine: recipe %q bound %q, %v", recipeOf(b.ID), boundTo(first), err)
	}
	if again, err := setup(&first, "machine-b", bKey); err != nil || again.ID != b.ID {
		t.Fatalf("retried setup in the bound session: %v", err)
	}
	// A second session of the same recipe (another holder of the token) cannot take B over.
	second := start(tok)
	if _, err := setup(&second, "machine-b", bKey); !errors.Is(err, ErrRecipeMachineExists) || boundTo(second) != "" {
		t.Fatalf("a second session of the recipe took over its sibling: bound %q, %v", boundTo(second), err)
	}
	// Nor can a session of another recipe.
	other := start(otherTok)
	if _, err := setup(&other, "machine-b", bKey); !errors.Is(err, ErrRecipeMachineExists) || recipeOf(b.ID) != recipeID {
		t.Fatalf("another recipe adopted the machine: recipe %q, %v", recipeOf(b.ID), err)
	}
	// The session bound to B sets up no new machine.
	if _, err := setup(&first, "machine-c", newIntegrationPublicIdentityKey(t)); !errors.Is(err, ErrRecipeSessionUsed) || boundTo(first) != b.ID {
		t.Fatalf("a bound session set up a new machine: bound %q, %v", boundTo(first), err)
	}
	// The second, still unbound session pairs its own new machine.
	c, err := setup(&second, "machine-c", newIntegrationPublicIdentityKey(t))
	if err != nil || recipeOf(c.ID) != recipeID || boundTo(second) != c.ID {
		t.Fatalf("second session's new machine: recipe %q bound %q, %v", recipeOf(c.ID), boundTo(second), err)
	}
	// A normal (non-recipe) session setting up a recipe machine keeps it in its recipe and rebinds nothing.
	if again, err := setup(nil, "machine-b", bKey); err != nil || again.ID != b.ID || recipeOf(b.ID) != recipeID || boundTo(first) != b.ID {
		t.Fatalf("normal setup of a recipe machine: recipe %q bound %q, %v", recipeOf(b.ID), boundTo(first), err)
	}
	// A stale request: the session was unbound when authenticated, then got bound to another machine before Setup.
	// The bind then changes no row and the whole setup is refused, with nothing written.
	stale := start(tok)
	p, err := device.Authenticate(ctx, stale.access)
	if err != nil || p.MachineID != "" {
		t.Fatalf("stale session: %+v %v", p, err)
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.cli_client_sessions SET user_machine_id=$2 WHERE id=$1`, p.SessionID, c.ID); err != nil {
		t.Fatal(err)
	}
	staleKey := newIntegrationPublicIdentityKey(t)
	if _, err := service.Setup(auth.WithRecipe(ctx, p.RecipeID, p.MachineID), userID, SetupInput{Alias: "machine-stale", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: staleKey, RuntimeVersions: json.RawMessage(`{"pb":"dev-aaaaaaaa"}`), CLIClientSessionID: p.SessionID}); !errors.Is(err, ErrRecipeSessionUsed) {
		t.Fatalf("stale unbound context setup: %v, want ErrRecipeSessionUsed", err)
	}
	var created int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.user_machines WHERE public_identity_key=$1`, staleKey).Scan(&created); err != nil || created != 0 || boundTo(stale) != c.ID {
		t.Fatalf("refused stale setup wrote a machine (%d, %v) or rebound the session to %q", created, err, boundTo(stale))
	}
}
