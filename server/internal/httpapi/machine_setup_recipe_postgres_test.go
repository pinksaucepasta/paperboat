package httpapi

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// P06-B review B2 at the HTTP boundary: a recipe session that is not bound to an existing machine gets
// 409 recipe_machine_exists from POST /v1/machines/setup, even when the machine is already the same
// recipe's (another holder of the token), and the machine stays untouched.
func TestMachineSetupRecipeSessionRefusesExistingMachinePostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated VPS PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	owner, machineID, recipeID := "usr_setup_recipe_"+suffix, "machine_setup_recipe_"+suffix, "rcp_setup_recipe_"+suffix
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$2,$3,'active')`, owner, "workos_"+owner, owner+"@example.test")
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.RawURLEncoding.EncodeToString(pub)
	exec(`INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, machineID, owner)
	exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,public_identity_key,installation_generation) VALUES($1,$2,$1,'setup-recipe','linux','amd64','/workspace','online','occupied',$3,1)`, machineID, owner, key)
	exec(`INSERT INTO recipes(id,token_id,account_id,name,source,canonical,auth_hash,expires_at) VALUES($1,$1,$2,'setup-recipe','','{}'::jsonb,sha256(convert_to($1,'UTF8')),now()+interval '1 hour')`, recipeID, owner)
	exec(`INSERT INTO recipe_machines(machine_id,recipe_id) VALUES($1,$2)`, machineID, recipeID)
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		_, _ = store.SQL().ExecContext(c, `DELETE FROM recipe_machines WHERE recipe_id=$1`, recipeID)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM recipes WHERE id=$1`, recipeID)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM user_machines WHERE id=$1`, machineID)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM control_environments WHERE id=$1`, machineID)
	})
	service := usermachines.New(store, audit.NewWriter(store), usermachines.Policy{PairingLifetime: time.Minute, AllowedPlatforms: []string{"linux"}}, nil)
	service.ConfigureMachineControl(nil, "https://api.paperboat.test")
	if err := service.ConfigureRuntimeRoute("runtime.example.test", 38080); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := store.SQL().QueryRowContext(ctx, `SELECT to_jsonb(m)::text FROM user_machines m WHERE id=$1`, machineID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	body := `{"alias":"setup-recipe","platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"` + key + `","runtime_versions":{"pb":"test"}}`
	r := httptest.NewRequest(http.MethodPost, "/v1/machines/setup", strings.NewReader(body))
	// An unbound session of the machine's own recipe: what a second holder of the recipe token gets.
	r = r.WithContext(clientContext(ctx, auth.ClientPrincipal{SessionID: "session_setup_recipe_" + suffix, RecipeID: recipeID, User: auth.User{ID: owner}}))
	w := httptest.NewRecorder()
	machineSetup(service)(w, r)
	var refusal ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode %d %s: %v", w.Code, w.Body.String(), err)
	}
	if w.Code != http.StatusConflict || refusal.Error.Code != "recipe_machine_exists" || !strings.Contains(refusal.Error.Message, "only adds new machines") {
		t.Fatalf("got %d %q %q, want 409 recipe_machine_exists", w.Code, refusal.Error.Code, refusal.Error.Message)
	}
	var after string
	if err := store.SQL().QueryRowContext(ctx, `SELECT to_jsonb(m)::text FROM user_machines m WHERE id=$1`, machineID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("refused setup changed the machine:\n%s\n%s", before, after)
	}
}
