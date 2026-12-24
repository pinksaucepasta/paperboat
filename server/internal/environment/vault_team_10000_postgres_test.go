package environment

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A 10,000-member team rotates its ENV key in one request, and removing a member afterwards revokes
// their access and deletes their key copy at once without re-keying.
func TestPostgresVaultTeamTenThousandMembers(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN for isolated vault scope transactions")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(dsn), "_test") {
		t.Fatal("isolated test database required")
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	setup, setupCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	err = db.Migrate(setup, store)
	setupCancel()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	const issuer = "https://control.example"
	suffix := strings.ReplaceAll(time.Now().UTC().Format("20060102150405.000000000"), ".", "")
	owner, team := "v10kowner_"+suffix, "v10kteam_"+suffix
	members := make([]string, MaximumVaultTeamMembers()-1)
	for i := range members {
		members[i] = fmt.Sprintf("v10km%05d_%s", i, suffix)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT id,id,id||'@invalid.test','active' FROM unnest($1::text[]) id`, append([]string{owner}, members...))
	service := NewService(store, nil, nil, issuer)
	first := passwordVaultFixture(t, issuer, owner, 1, make([]byte, 32))
	if _, err := service.PutPasswordVault(ctx, owner, first); err != nil {
		t.Fatal(err)
	}
	recipients := make([]PasswordVaultMetadata, len(members))
	var failed error
	var mu sync.Mutex
	var wg sync.WaitGroup
	work := make(chan int)
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range work {
				raw := passwordVaultFixture(t, issuer, members[i], 1, make([]byte, 32))
				// Parallel first vaults conflict under serializable isolation, and with the other packages' tests beside them
				// they can fill PostgreSQL's pool of such conflicts (53200); a real client retries.
				retry := func(err error) bool {
					return err != nil && (strings.Contains(err.Error(), "40001") || strings.Contains(err.Error(), "53200"))
				}
				_, err := service.PutPasswordVault(ctx, members[i], raw)
				for attempt := 0; retry(err) && attempt < 50; attempt++ {
					time.Sleep(time.Duration(attempt+1) * 5 * time.Millisecond)
					_, err = service.PutPasswordVault(ctx, members[i], raw)
				}
				if err == nil {
					recipients[i], err = ParsePasswordVaultMetadata(raw, issuer, members[i])
				}
				if err != nil {
					mu.Lock()
					failed = err
					mu.Unlock()
				}
			}
		}()
	}
	for i := range members {
		work <- i
	}
	close(work)
	wg.Wait()
	if failed != nil {
		t.Fatal(failed)
	}
	exec(`INSERT INTO teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES($1,$2,'active',10000,now()-interval '1 hour',now()+interval '1 hour')`, "v10k_billing_"+suffix, team)
	writer, _ := ParsePasswordVaultMetadata(first, issuer, owner)
	firstDigest := sha256.Sum256(first)
	nextRaw := passwordVaultFixtureByte(t, issuer, owner, 2, firstDigest[:], 9)
	next, _ := ParsePasswordVaultMetadata(nextRaw, issuer, owner)
	scopeRaw := vaultScopeFixture(t, fixtureScopeHeader(team, "team", owner, 1, 1, 1, make([]byte, 32)), 11)
	create := VaultTeamCreate{OperationID: "create_" + suffix, TeamID: team, VaultEnvelope: b64Vault(nextRaw), ScopeEnvelope: b64Vault(scopeRaw)}
	create.GrantEnvelope = b64Vault(vaultGrantFixture(t, fixtureGrantClaims(team, create.OperationID, 1, 1, writer, next), 11))
	if err := store.SQL().QueryRowContext(ctx, `SELECT generation FROM teams WHERE team_id=$1`, team).Scan(&create.ExpectedTeamGeneration); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateVaultTeam(ctx, owner, create); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) SELECT $1,id,1,'admin',true FROM unnest($2::text[]) id`, team, members)
	// Give admins team ENV read/write as compiled policy rows (role:admin, like the default policy); one
	// policy write per member would dominate the fixture. A later policy refresh recompiles from source.
	exec(`INSERT INTO workspace_policies(team_id,version,source,digest,message) SELECT $1,1,'{"rules": []}','sha256:'||encode(sha256(convert_to('{"rules": []}','UTF8')),'hex'),'' WHERE NOT EXISTS(SELECT 1 FROM workspace_policies WHERE team_id=$1)`, team)
	exec(`INSERT INTO workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports) SELECT p.id,100000+n,false,'role','admin','env',$1,a,int4range(1,65536) FROM workspace_policies p CROSS JOIN unnest(ARRAY['env_read','env_write']) WITH ORDINALITY AS x(a,n) WHERE p.team_id=$1`, team)
	exec(`UPDATE teams SET generation=generation+1 WHERE team_id=$1`, team)
	state, err := service.GetVaultTeam(ctx, owner, team)
	if err != nil {
		t.Fatal(err)
	}
	withAccess := 0
	for _, m := range state.Members {
		if m.Active && (m.EnvPermission == "read" || m.EnvPermission == "write") {
			withAccess++
		}
	}
	if len(state.Members) != MaximumVaultTeamMembers() || withAccess != MaximumVaultTeamMembers() {
		t.Fatalf("fixture team has %d members, %d with ENV access", len(state.Members), withAccess)
	}

	nextDigest := sha256.Sum256(nextRaw)
	thirdRaw := passwordVaultFixtureByte(t, issuer, owner, 3, nextDigest[:], 10)
	third, _ := ParsePasswordVaultMetadata(thirdRaw, issuer, owner)
	scopeDigest := sha256.Sum256(scopeRaw)
	rotation := VaultTeamRotate{OperationID: "rotate_" + suffix, ExpectedTeamGeneration: state.Generation, RemoveAccountIDs: []string{},
		ScopeEnvelope: b64Vault(vaultScopeFixture(t, fixtureScopeHeader(team, "team", owner, 2, 2, 2, scopeDigest[:]), 11)), VaultEnvelope: b64Vault(thirdRaw)}
	rotation.GrantEnvelopes = append(rotation.GrantEnvelopes, b64Vault(vaultGrantFixture(t, fixtureGrantClaims(team, rotation.OperationID, 2, 1, third, third), 11)))
	for i := range members {
		rotation.GrantEnvelopes = append(rotation.GrantEnvelopes, b64Vault(vaultGrantFixture(t, fixtureGrantClaims(team, rotation.OperationID, 2, 1, third, recipients[i]), 11)))
	}
	started := time.Now()
	rotated, err := service.RotateVaultTeam(ctx, owner, team, rotation)
	elapsed := time.Since(started)
	if err != nil || rotated.KeyEpoch != 2 {
		t.Fatalf("10,000-member rotate: %v", err)
	}
	t.Logf("10,000-member team rotate committed in %s", elapsed)
	var grants int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM environment_vault_team_grants WHERE team_id=$1 AND team_epoch=2`, team).Scan(&grants); err != nil || grants != MaximumVaultTeamMembers() {
		t.Fatalf("rotate stored %d grants: %v", grants, err)
	}

	// Removing one member: instant, their key copy is gone, they are refused, and nobody is re-keyed.
	gone := members[len(members)/2]
	if inbox, err := service.ListVaultGrants(ctx, gone); err != nil || len(inbox) != 1 {
		t.Fatalf("member grant before removal: %d %v", len(inbox), err)
	}
	authority := teams.NewService(store)
	current, err := authority.Get(ctx, owner, team)
	if err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	if _, err := authority.Mutate(ctx, owner, team, teams.MutationRequest{OperationID: "remove_" + suffix, ExpectedGeneration: current.Generation, Action: "remove", AccountID: gone}); err != nil {
		t.Fatal(err)
	}
	t.Logf("removing one member of a 10,000-member team took %s", time.Since(started))
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM environment_vault_team_grants WHERE team_id=$1 AND account_id=$2`, team, gone).Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("removed member keeps %d key copies: %v", grants, err)
	}
	if inbox, err := service.ListVaultGrants(ctx, gone); err != nil || len(inbox) != 0 {
		t.Fatalf("removed member still lists %d grants: %v", len(inbox), err)
	}
	if _, err := service.GetVaultScope(ctx, gone, team, "team", team, ""); !errors.Is(err, ErrKeyAuthorizationRequired) {
		t.Fatalf("removed member read the team scope: %v", err)
	}
	after, err := service.GetVaultTeam(ctx, owner, team)
	if err != nil || after.KeyEpoch != 2 {
		t.Fatalf("removal re-keyed the team: epoch %d %v", after.KeyEpoch, err)
	}
	if inbox, err := service.ListVaultGrants(ctx, members[0]); err != nil || len(inbox) != 1 {
		t.Fatalf("remaining member lost their grant: %d %v", len(inbox), err)
	}
}
