package usermachines

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// P06-B review B2: a recipe session made any existing machine of the account a recipe machine with only the
// machine's public identity key (no consent from the machine, the root check runs on the client only). A recipe
// now pairs new machines only; an existing machine is set up again only when it is already that recipe's.
func TestRecipeSessionCannotAdoptAnExistingMachine(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	userID := "usr_recipe_adopt_" + suffix
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$2,$3,'active')`, userID, "workos_"+suffix, "recipe-adopt-"+suffix+"@example.test"); err != nil {
		t.Fatal(err)
	}
	service := New(store, audit.NewWriter(store), Policy{PairingLifetime: 10 * time.Minute, AllowedPlatforms: []string{"linux"}}, testSeatAuthorizer{})
	service.ConfigureInstallationEncryption("recipe-adopt-key")
	service.ConfigureMachineControl(nil, "https://api.paperboat.test")
	service.ConfigureHelperEnrollment(func(context.Context, string, string, string, time.Duration) (HelperEnrollmentGrant, error) {
		return HelperEnrollmentGrant{EnrollmentID: "henr_recipe_adopt_" + suffix, HelperID: "helper_recipe_adopt_" + suffix, Credential: "recipe-adopt-credential", ExpiresAt: time.Now().UTC().Add(10 * time.Minute)}, nil
	})
	if err := service.ConfigureRuntimeRoute("runtime.example.test", 38080); err != nil {
		t.Fatal(err)
	}
	newRecipe := func(name string) string {
		t.Helper()
		id, session := "rcp_adopt_"+name+"_"+suffix, "cli_adopt_"+name+"_"+suffix
		tokenID, err := recipe.NewID()
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256([]byte(id))
		canonical, _ := json.Marshal(map[string]any{"expires": "90d"})
		for _, stmt := range []struct {
			q    string
			args []any
		}{
			{`INSERT INTO paperboat.recipes(id,token_id,account_id,name,source,canonical,auth_hash,expires_at) VALUES($1,$5,$2,'adopt-'||substr(md5($1),1,8),'',$4,$3,now()+interval '1 hour')`, []any{id, userID, hash[:], canonical, tokenID}},
			{`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,recipe_id) VALUES($1,$2,'recipe','recipe','container','linux','{machines:connect}','active',now(),now(),$3)`, []any{session, userID, id}},
		} {
			if _, err := store.SQL().ExecContext(ctx, stmt.q, stmt.args...); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		for _, q := range []string{
			`DELETE FROM paperboat.cli_client_sessions WHERE user_id=$1`,
			`DELETE FROM paperboat.recipe_machines WHERE recipe_id IN (SELECT id FROM paperboat.recipes WHERE account_id=$1)`,
			`DELETE FROM paperboat.recipes WHERE account_id=$1`,
		} {
			_, _ = store.SQL().ExecContext(c, q, userID)
		}
	})
	recipeID, otherRecipe := newRecipe("one"), newRecipe("two")
	setup := func(ctx context.Context, alias, key string) (UserMachine, error) {
		return service.Setup(ctx, userID, SetupInput{Alias: alias, Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"dev-aaaaaaaa"}`)})
	}
	recipeOf := func(machineID string) string {
		t.Helper()
		var id string
		err := store.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT recipe_id FROM paperboat.recipe_machines WHERE machine_id=$1),'')`, machineID).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	// A machine the user paired normally.
	plainKey := newIntegrationPublicIdentityKey(t)
	plain, err := setup(ctx, "plain", plainKey)
	if err != nil {
		t.Fatal(err)
	}
	inRecipe := auth.WithRecipe(ctx, recipeID, "")
	if _, err := setup(inRecipe, "plain", plainKey); !errors.Is(err, ErrRecipeMachineExists) {
		t.Fatalf("a recipe session set up an existing machine with only its public key: %v", err)
	}
	if got := recipeOf(plain.ID); got != "" {
		t.Fatalf("the existing machine became recipe %q's machine", got)
	}
	// The user's own setup of that machine is unchanged.
	if _, err := setup(ctx, "plain", plainKey); err != nil {
		t.Fatalf("the user's own setup of the machine: %v", err)
	}

	// A new machine pairs from the recipe, and a retried setup of the same machine still works.
	freshKey := newIntegrationPublicIdentityKey(t)
	fresh, err := setup(inRecipe, "fresh", freshKey)
	if err != nil || recipeOf(fresh.ID) != recipeID {
		t.Fatalf("new recipe machine: recipe %q, %v", recipeOf(fresh.ID), err)
	}
	if again, err := setup(inRecipe, "fresh", freshKey); err != nil || again.ID != fresh.ID {
		t.Fatalf("retried recipe setup of its own machine: %v", err)
	}
	if _, err := setup(auth.WithRecipe(ctx, recipeID, fresh.ID), "fresh", freshKey); err != nil {
		t.Fatalf("setup again from the session bound to the machine: %v", err)
	}
	// Another recipe cannot take the machine over.
	if _, err := setup(auth.WithRecipe(ctx, otherRecipe, ""), "fresh", freshKey); !errors.Is(err, ErrRecipeMachineExists) || recipeOf(fresh.ID) != recipeID {
		t.Fatalf("another recipe adopted the machine: recipe %q, %v", recipeOf(fresh.ID), err)
	}
	// A session bound to one machine of the recipe cannot take over another machine of the same recipe.
	secondKey := newIntegrationPublicIdentityKey(t)
	second, err := setup(inRecipe, "second", secondKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := setup(auth.WithRecipe(ctx, recipeID, fresh.ID), "second", secondKey); !errors.Is(err, ErrRecipeMachineExists) {
		t.Fatalf("a session bound to %s set up %s: %v", fresh.ID, second.ID, err)
	}
}
