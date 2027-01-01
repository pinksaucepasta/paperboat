package usermachines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
)

// An account that a company's sign-in made adds no machine, to Personal or to a team, by no way, before its person signed in
// to it once: the machine would keep its own credential after that sign-in ended everything else.
func TestAnUnconfirmedAccountAddsNoMachinePostgres(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	suffix := fmt.Sprint(time.Now().UnixNano())
	account, team := "usr_confirm_"+suffix, "confirm-"+suffix
	deviceTypeFixture(t, store, account, suffix)
	service := deviceTypeService(t, store)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, account)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, account)
	setup := func() error {
		_, err := service.Setup(ctx, account, SetupInput{Alias: "studio", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/home/paperboat", PublicIdentityKey: newIntegrationPublicIdentityKey(t), RuntimeVersions: json.RawMessage(`{"pb":"test"}`)})
		return err
	}
	pair := func(token string) error {
		_, err := service.CreatePairing(ctx, PairingInput{Verifier: "verifier-with-enough-length-" + suffix, EnrollmentToken: token, Alias: "paired", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/workspace", RuntimeVersions: json.RawMessage(`{"pb":"test"}`), PublicIdentityKey: newIntegrationPublicIdentityKey(t)})
		return err
	}
	start := func(key, team string) (EnrollmentStart, error) {
		return service.StartEnrollmentWithOptions(ctx, account, key+suffix, EnrollmentOptions{Origin: byPerson, WorkspaceTeamID: team})
	}
	// The last door, for a command that exists already.
	early, err := start("early", "")
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.users SET made_by_company='team' WHERE id=$1`, account)
	refused := func(what string, err error) {
		t.Helper()
		var confirm *emailpolicy.ConfirmFirstError
		if !errors.As(err, &confirm) || confirm.Email != account+"@example.test" {
			t.Fatalf("%s: %v, want to confirm the email first", what, err)
		}
	}
	refused("pb install", setup())
	_, err = start("personal", "")
	refused("a command for Personal", err)
	_, err = start("team", team)
	refused("a command for the team", err)
	refused("pairing", pair(early.BootstrapToken))
	var machines int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.user_machines WHERE user_id=$1`, account).Scan(&machines); err != nil || machines != 0 {
		t.Fatalf("%d machines (%v)", machines, err)
	}

	exec(`UPDATE paperboat.users SET made_by_company=NULL WHERE id=$1`, account) // its person signed in
	if err := setup(); err != nil {
		t.Fatalf("pb install afterwards: %v", err)
	}
	if _, err = start("team-after", team); err != nil {
		t.Fatalf("a command for the team afterwards: %v", err)
	}
}
