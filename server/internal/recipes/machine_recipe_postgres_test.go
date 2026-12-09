package recipes

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// POST /v1/machine-recipe: a machine reads its own recipe by its id alone, with the recipe's token id and its
// machine id for the root host service to compare with its pin.
func TestMachineRecipeForMachine(t *testing.T) {
	f := newFixture(t)
	tok := f.token()
	created, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "ci", Source: "{\"max_machines\": 5}", TokenID: tok.ID, Auth: tok.Auth(), PublicKey: tok.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	otherTok := f.token()
	other, err := f.service.Create(f.ctx, f.account, f.personal, Input{Name: "other", Source: "{\"max_machines\": 5}", TokenID: otherTok.ID, Auth: otherTok.Auth(), PublicKey: otherTok.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	db, plain := "mrcdb_"+f.web, "mrcplain_"+f.web
	for alias, m := range map[string]string{"db": db, "plain": plain} {
		f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,last_seen_at)
		 VALUES($1,$2,$1,$3,'linux','amd64','/w','online','occupied',true,now())`, m, f.account, alias)
	}
	f.exec(`INSERT INTO paperboat.recipe_machines(machine_id,recipe_id) VALUES($1,$2)`, f.web, created.ID)
	f.exec(`INSERT INTO paperboat.recipe_machines(machine_id,recipe_id) VALUES($1,$2)`, db, other.ID)

	got, err := f.service.MachineRecipeForMachine(f.ctx, f.web)
	if err != nil || got.ID != created.ID || got.Name != "ci" || got.TokenID != tok.ID || got.MachineID != f.web || got.MachineKey != nil || got.Revision != 1 {
		t.Fatalf("own recipe: %+v %v", got, err)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"id", "name", "revision", "recipe", "vaults", "token_id", "machine_id"} {
		if _, ok := wire[field]; !ok {
			t.Fatalf("answer lacks %q: %s", field, encoded)
		}
	}
	if _, ok := wire["machine_key"]; ok {
		t.Fatalf("machine_key before a rotate: %s", encoded)
	}
	// Each machine gets only its own recipe.
	if got, err := f.service.MachineRecipeForMachine(f.ctx, db); err != nil || got.ID != other.ID || got.TokenID != otherTok.ID || got.MachineID != db {
		t.Fatalf("other machine's recipe: %+v %v", got, err)
	}
	for _, m := range []string{plain, "", "mrcnone_" + f.web} {
		if _, err := f.service.MachineRecipeForMachine(f.ctx, m); !errors.Is(err, ErrNotRecipeMachine) {
			t.Fatalf("machine %q: want ErrNotRecipeMachine, got %v", m, err)
		}
	}

	// A rotate leaves the new key sealed to the machine; the token id stays.
	next := recipe.Token{ID: tok.ID, Secret: f.token().Secret}
	var confirm *ConfirmError
	if _, err := f.service.Rotate(f.ctx, f.account, f.personal, "ci", next.Auth(), next.PublicKey(), nil, nil, ""); !errors.As(err, &confirm) {
		t.Fatalf("rotate without code: %v", err)
	}
	if _, err := f.service.Rotate(f.ctx, f.account, f.personal, "ci", next.Auth(), next.PublicKey(), nil, []MachineKey{{MachineID: f.web, Sealed: []byte("sealed")}}, confirm.Code); err != nil {
		t.Fatal(err)
	}
	if got, err := f.service.MachineRecipeForMachine(f.ctx, f.web); err != nil || string(got.MachineKey) != "sealed" || got.TokenID != tok.ID {
		t.Fatalf("after rotate: %+v %v", got, err)
	}

	// Revoked: the machine row stays until removal finishes (the fake remover keeps it).
	if _, _, err := f.service.Revoke(f.ctx, f.account, f.personal, "ci", ""); !errors.As(err, &confirm) {
		t.Fatalf("revoke without code: %v", err)
	}
	if _, _, err := f.service.Revoke(f.ctx, f.account, f.personal, "ci", confirm.Code); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.MachineRecipeForMachine(f.ctx, f.web); !errors.Is(err, ErrRevoked) {
		t.Fatalf("revoked recipe: want ErrRevoked, got %v", err)
	}
	if got, err := f.service.MachineRecipeForMachine(f.ctx, db); err != nil || got.ID != other.ID {
		t.Fatalf("the other recipe after revoking ci: %+v %v", got, err)
	}
}
