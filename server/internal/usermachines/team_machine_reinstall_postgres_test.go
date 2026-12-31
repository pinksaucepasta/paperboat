package usermachines

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A team's machine is set up, recovered and paired again by whoever manages it, whoever enrolled it, and stays the team's.
// Nobody else gets anything for it: no member, no other team's admin, and not its enroller once they left.
func TestReinstallingATeamsMachinePostgres(t *testing.T) {
	store, ctx := testStore(t), t.Context()
	suffix := uuid.NewString()[:8]
	enroller, admin, member, stranger, team := "re_enroller_"+suffix, "re_admin_"+suffix, "re_member_"+suffix, "re_stranger_"+suffix, "re-team-"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	for _, account := range []string{enroller, admin, member, stranger} {
		deviceTypeFixture(t, store, account, suffix)
		exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES('cli_'||$1::text,$1,'paperboat-cli','pb','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, account)
	}
	signer, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	enrollments := controlplane.NewEnrollmentService(store, signer, audit.NewWriter(store), "https://api.paperboat.test", "team-enrollment-key")
	service := deviceTypeService(t, store)
	service.ConfigureCLIAuth("paperboat-cli", []string{"account:read", "machines:connect", "session:refresh"}, 5*time.Minute, 24*time.Hour, "team-cli-hash")
	convert := func(g controlplane.EnrollmentGrant, err error) (HelperEnrollmentGrant, error) {
		return HelperEnrollmentGrant{EnrollmentID: g.EnrollmentID, HelperID: g.HelperID, Credential: g.Credential, ExpiresAt: g.ExpiresAt}, err
	}
	service.ConfigureHelperEnrollment(func(ctx context.Context, actor, operation, scope string, lifetime time.Duration) (HelperEnrollmentGrant, error) {
		return convert(enrollments.Issue(ctx, actor, operation, scope, lifetime))
	})
	service.ConfigureHelperRecovery(func(ctx context.Context, actor, operation, scope, helper string, lifetime time.Duration) (HelperEnrollmentGrant, error) {
		return convert(enrollments.RecoverHelper(ctx, actor, operation, scope, helper, lifetime))
	})
	service.ConfigureAuthenticatedHelperEnrollment(
		func(ctx context.Context, actor, operation, scope string, lifetime time.Duration, guard HelperEnrollmentAuthorityGuard) (HelperEnrollmentGrant, error) {
			return PersistAuthenticatedHelperEnrollment(ctx, store, scope, guard, func(ctx context.Context) (HelperEnrollmentGrant, error) {
				return convert(enrollments.Issue(ctx, actor, operation, scope, lifetime))
			})
		},
		func(ctx context.Context, actor, operation, scope, helper string, lifetime time.Duration, guard HelperEnrollmentAuthorityGuard) (HelperEnrollmentGrant, error) {
			return PersistAuthenticatedHelperEnrollment(ctx, store, scope, guard, func(ctx context.Context) (HelperEnrollmentGrant, error) {
				return convert(enrollments.RecoverHelper(ctx, actor, operation, scope, helper, lifetime))
			})
		},
	)
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.RawURLEncoding.EncodeToString(public)
	setup := func(account string) (UserMachine, error) {
		return service.Setup(ctx, account, SetupInput{Alias: "shared", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/workspace", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"test"}`)})
	}
	machine, err := setup(enroller)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1),($3,$4,1)`, team, admin, "other-"+team, stranger)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'admin',true),($1,$4,1,'member',true),($5,$6,1,'admin',true)`, team, enroller, admin, member, "other-"+team, stranger)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES('team:'||$1::text,$1,'active',5,now()-interval '1 hour',now()+interval '1 hour')`, team)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, machine.ID, enroller)
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, machine.ID, team)

	prepare := func(account string) (AuthenticatedMachineInstallationInput, error) {
		in := AuthenticatedMachineInstallationInput{OperationID: "operation_" + uuid.NewString(), Verifier: "team-verifier-" + uuid.NewString(), PublicIdentityKey: key, InstallationGeneration: machine.InstallationGeneration}
		_, err := service.PrepareAuthenticatedMachineInstallation(ctx, account, "cli_"+account, machine.ID, in)
		return in, err
	}
	usedToken := ""
	pair := func(account string, token bool) (string, error) {
		t.Helper()
		name := uuid.NewString()
		in := PairingInput{Alias: "shared", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/workspace", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"test"}`), Verifier: "team-pairing-verifier-" + name}
		if token {
			start, err := service.StartEnrollment(ctx, account, name)
			if err != nil {
				t.Fatal(err)
			}
			in.EnrollmentToken = start.BootstrapToken
			usedToken = start.BootstrapToken
			_, err = service.CreatePairing(ctx, in)
			return in.Verifier, err
		}
		pairing, err := service.CreatePairing(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		_, err = service.Approve(ctx, account, pairing.UserCode)
		return in.Verifier, err
	}
	// enroll takes the prepared material as the machine does and gives the machine its new identity.
	enroll := func(account, verifier string) (session string) {
		t.Helper()
		material, err := service.ConsumeInstallationForIdentity(ctx, verifier, key)
		if err != nil {
			t.Fatalf("material for %s: %v", account, err)
		}
		var fields struct {
			MachineID     string `json:"user_machine_id"`
			Credential    string `json:"enrollment_credential"`
			ClientSession struct {
				SessionID string `json:"session_id"`
			} `json:"client_session"`
		}
		if err := json.Unmarshal(material, &fields); err != nil || fields.MachineID != machine.ID {
			t.Fatalf("material for %s is for machine %q, %v", account, fields.MachineID, err)
		}
		if _, err := enrollments.Exchange(ctx, fields.Credential, public); err != nil {
			t.Fatalf("enroll for %s: %v", account, err)
		}
		return fields.ClientSession.SessionID
	}
	stays := func(when string) {
		t.Helper()
		var same bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT owner_team_id=$2 AND user_id=$3 AND deleted_at IS NULL AND (SELECT count(*)=1 FROM paperboat.user_machines WHERE public_identity_key=$4)
 AND (SELECT count(*)=1 FROM paperboat.team_resource_bindings WHERE resource_id=$1 AND active) FROM paperboat.user_machines WHERE id=$1`, machine.ID, team, enroller, key).Scan(&same); err != nil || !same {
			t.Errorf("%s: the machine is not the same one of the team any more (%v)", when, err)
		}
	}
	again := func(when, account string) (session string) {
		t.Helper()
		if got, err := setup(account); err != nil || got.ID != machine.ID {
			t.Fatalf("%s, setup = %q, %v", when, got.ID, err)
		}
		in, err := prepare(account)
		if err != nil {
			t.Fatalf("%s, install again: %v", when, err)
		}
		enroll(account, in.Verifier)
		if _, err := service.ConsumeInstallationForIdentityState(ctx, in.Verifier, key, true); err != nil {
			t.Errorf("%s, resume an enrolled machine: %v", when, err)
		}
		exec(`UPDATE paperboat.user_machine_pairings SET expires_at=now()-interval '1 minute' WHERE user_machine_id=$1 AND state='consumed'`, machine.ID)
		enroll(account, in.Verifier) // recovery: the machine lost what it was given
		for _, token := range []bool{true, false} {
			verifier, err := pair(account, token)
			if err != nil {
				t.Fatalf("%s, pair (install command %v): %v", when, token, err)
			}
			if token {
				if got, err := service.PairedMachine(ctx, usedToken); !errors.Is(err, ErrEnrollmentTokenInvalid) {
					t.Errorf("%s, a token whose machine has not enrolled: %+v, %v", when, got, err)
				}
			}
			session = enroll(account, verifier)
			if token {
				// Windows trusts the account the machine is kept under, not the installer's.
				if got, err := service.PairedMachine(ctx, usedToken); err != nil || got.AccountID != account || got.MachineID != machine.ID || got.MachineAccountID != enroller {
					t.Errorf("%s, the paired machine = %+v, %v", when, got, err)
				}
			}
		}
		if _, places, ok, err := service.EnrolledMachineWorkspaces(ctx, account, machine.ID); err != nil || !ok || len(places) != 1 || places[0] != team {
			t.Errorf("%s, sign in again on it: %v %v %v", when, places, ok, err)
		}
		stays(when)
		return session
	}
	refused := func(when, account string) {
		t.Helper()
		if _, err := setup(account); !errors.Is(err, ErrMachineIdentityConflict) {
			t.Errorf("%s, setup: %v", when, err)
		}
		if _, err := prepare(account); !errors.Is(err, ErrInvalidMachineInstallation) {
			t.Errorf("%s, install again: %v", when, err)
		}
		for _, token := range []bool{true, false} {
			if _, err := pair(account, token); !errors.Is(err, ErrMachineIdentityConflict) {
				t.Errorf("%s, pair (install command %v): %v", when, token, err)
			}
		}
		// Nor when the request is wrong too: the answer is the same, whatever else they ask for.
		if _, err := service.Setup(ctx, account, SetupInput{Alias: "shared", Platform: "linux", Architecture: "arm64", WorkspaceRoot: "/workspace", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"test"}`)}); !errors.Is(err, ErrMachineIdentityConflict) {
			t.Errorf("%s, setup as another system: %v", when, err)
		}
		if _, places, ok, err := service.EnrolledMachineWorkspaces(ctx, account, machine.ID); err != nil || ok || len(places) != 0 {
			t.Errorf("%s, sign in again on it: %v %v %v", when, places, ok, err)
		}
		if _, err := store.Queries().GetOwnedActiveUserMachineForControl(ctx, dbsqlc.GetOwnedActiveUserMachineForControlParams{ID: machine.ID, UserID: account}); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("%s, control of it: %v", when, err)
		}
		if account != enroller { // the machine itself renews in the enroller's name, with its own key
			if _, err := enrollments.Issue(ctx, account, "refused-"+uuid.NewString(), machine.EnvironmentID, time.Minute); !errors.Is(err, controlplane.ErrEnrollmentInvalid) {
				t.Errorf("%s, a new identity: %v", when, err)
			}
		}
		stays(when)
	}
	again("the enroller", enroller)
	again("another admin", admin)
	refused("a member", member)
	refused("another team's admin", stranger)
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, enroller)
	refused("the enroller who left", enroller)
	session := again("an admin, the enroller left", admin)

	// An admin at their own machine limit still sets up a team's machine whose seat was released.
	exec(`UPDATE paperboat.user_machines SET seat_state='released',state='offline',online=false WHERE id=$1`, machine.ID)
	service.seats = limitSeatAuthorizer{}
	if got, err := setup(admin); err != nil || got.ID != machine.ID {
		t.Errorf("a team's released machine, the admin at their limit: %q, %v", got.ID, err)
	}

	service.seats = testSeatAuthorizer{}

	// An approval waits for a writer of the teams before it holds the machine: the writer takes the machine second.
	approval, err := service.CreatePairing(ctx, PairingInput{Alias: "shared", Platform: "linux", Architecture: "amd64", WorkspaceRoot: "/workspace", PublicIdentityKey: key, RuntimeVersions: json.RawMessage(`{"pb":"test"}`), Verifier: "team-lock-verifier-" + uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	approved := make(chan error, 1)
	if err := store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		go func() {
			_, err := service.Approve(t.Context(), admin, approval.UserCode)
			approved <- err
		}()
		select {
		case err := <-approved:
			return fmt.Errorf("the approval did not wait (%v)", err)
		case <-time.After(time.Second):
		}
		_, err := tx.Exec(ctx, `SELECT id FROM paperboat.user_machines WHERE id=$1 FOR UPDATE NOWAIT`, machine.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-approved; err != nil {
		t.Fatalf("the approval after the writer: %v", err)
	}

	// Removing the machine signs out whoever set it up, and ends what their sign-in on it had.
	digest := func(s string) []byte { sum := sha256.Sum256([]byte(s + suffix)); return sum[:] }
	exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,signer_public_key,issued_at,expires_at,key_id)
 VALUES($1,$2,$3,'cli',1,1,decode(repeat('00',200),'hex'),$4,$5,now(),now()+interval '1 day','key')`, digest("certificate"), admin, session, digest("quic"), digest("signer"))
	exec(`INSERT INTO paperboat.account_e2ee_keys(key_id,user_id,public_key,fingerprint,cli_client_session_id) VALUES($1,$2,$3,$3,$4)`, "aek_"+strings.Repeat("0", 12)+suffix, admin, digest("key"), session)
	if err := service.Delete(ctx, admin, machine.ID); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.cli_client_sessions WHERE id=$1`, session).Scan(&state); err != nil || state != "revoked" {
		t.Errorf("the machine's sign-in after its removal is %q, %v", state, err)
	}
	var live int
	if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.peer_endpoint_certificates WHERE endpoint_id=$1 AND revoked_at IS NULL)
 +(SELECT count(*) FROM paperboat.account_e2ee_keys WHERE cli_client_session_id=$1 AND revoked_at IS NULL)`, session).Scan(&live); err != nil || live != 0 {
		t.Errorf("%d certificates and keys of that sign-in are still good, %v", live, err)
	}
}
