package controlplane

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
)

// giveTeamConfigRepository connects a repository for the team, which has a plan, shares the member's machines with it and gives every
// machine the repository at url in the policy, by its ID as the server stores it, or one that is gone when the team has none there; ruleExtra is more of the rule, like `,"allow_other_repository":false`.
func giveTeamConfigRepository(t *testing.T, store *db.DB, team, connectedBy, member, url, ruleExtra string, machines ...string) {
	t.Helper()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO paperboat.team_config_repositories(team_id,external_repository_id,installation_id,display_name,clone_url,default_branch,connected_by) VALUES($1,'4242',77,'acme/config',$2,'main',$3)
 ON CONFLICT DO NOTHING`, []any{team, url, connectedBy}},
		{`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',9,now()-interval '1 hour',now()+interval '1 hour') ON CONFLICT DO NOTHING`, []any{team}},
		{`DELETE FROM paperboat.workspace_policies WHERE team_id=$1`, []any{team}},
		{`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) SELECT $1,1,'{"config_sync":[{"dst":["machine:*"],"repository":"#'||
 coalesce((SELECT external_repository_id||' '||display_name FROM paperboat.team_config_repositories WHERE team_id=$1 AND clone_url=$2),'404 acme/gone')||'"'||$3||'}]}','sha256:x'`, []any{team, url, ruleExtra}},
		{`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) SELECT $1,'machine',unnest($2::text[]),$3 ON CONFLICT DO NOTHING`, []any{team, machines, member}},
	} {
		if _, err := store.SQL().ExecContext(context.Background(), statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// applyConfigRule is `pb config sync apply` with the repository of the machine's rule.
func applyConfigRule(t *testing.T, service *ConfigAssignmentService, user, machine string) dbsqlc.ControlConfigAssignment {
	t.Helper()
	ctx := context.Background()
	rule, err := service.MachineRule(ctx, user, machine)
	if err != nil || rule.RepositoryID == "" {
		t.Fatalf("rule=%+v err=%v", rule, err)
	}
	version := int64(0)
	if current, err := service.Assignment(ctx, user, machine); err == nil {
		version = current.Version
	}
	assignment, err := service.ConfigureProjection(ctx, user, machine, rule.RepositoryID, "", ConfigModePullOnly, false, "", version, nil, nil, testConfigurationRevision, ConfigSourceTagRule)
	if err != nil {
		t.Fatal(err)
	}
	return assignment
}

// A team's repository is connected by its owner or an admin only, reaches exactly the machines its policy gives it to,
// read only and with nobody's own GitHub connection, and stays when the person who connected it leaves. All of it holds
// with the GitHub App and, on a server without one, with an access token of the team's.
func TestTeamConfigRepositoryFromConnectingToRemoving(t *testing.T) {
	t.Run("app", func(t *testing.T) { teamConfigRepositoryFromConnectingToRemoving(t, false) })
	t.Run("token", func(t *testing.T) { teamConfigRepositoryFromConnectingToRemoving(t, true) })
}

func teamConfigRepositoryFromConnectingToRemoving(t *testing.T, byToken bool) {
	store := openControlPlaneTestDB(t)
	ctx := context.Background()
	suffix := uniqueScope(t)
	owner, admin, member, outsider := "tcr_owner_"+suffix, "tcr_admin_"+suffix, "tcr_member_"+suffix, "tcr_out_"+suffix
	team := fmt.Sprintf("tcr-%x", sha256.Sum256([]byte(t.Name())))[:14]
	environment, machine := "tcr_env_"+suffix, "tcr_machine_"+suffix
	cleanupConfigTeamLifecycleFixture(t, store, []string{owner, admin, member, outsider}, []string{team}, []string{environment}, []string{machine})
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	for _, user := range []string{owner, admin, member, outsider} {
		exec(`INSERT INTO paperboat.users (id,workos_subject,primary_email,status) VALUES ($1,$1,$2,'active')`, user, user+"@example.test")
	}
	exec(`INSERT INTO paperboat.teams (team_id,owner_account,generation) VALUES ($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members (team_id,account_id,membership_generation,role,active) VALUES ($1,$2,1,'admin',true),($1,$3,1,'admin',true),($1,$4,1,'member',true)`, team, owner, admin, member)
	exec(`INSERT INTO paperboat.control_environments (id,workspace_id,owner_user_id) VALUES ($1,$2,$3)`, environment, "workspace_"+suffix, member)
	key := enrollmentTestPrivateKey(environment)
	exec(`INSERT INTO paperboat.user_machines (id,user_id,environment_id,alias,platform,architecture,workspace_root,public_identity_key,seat_state) VALUES ($1,$2,$3,'machine','linux','arm64','/workspace',$4,'occupied')`, machine, member, environment, base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))

	const url = "https://git.example.test/acme/config.git"
	service := NewConfigAssignmentService(store, nil, "warning")
	if err := service.ConnectTeamRepository(ctx, admin, team, "4242", ""); !errors.Is(err, ErrAssignmentUnavailable) {
		t.Fatalf("a server without the GitHub App key: %v", err)
	}
	asked := []string{}
	service.SetTeamRepositoryCheck(func(_ context.Context, user, repository, _ string) (TeamRepositoryGrant, error) {
		asked = append(asked, user)
		grant := TeamRepositoryGrant{InstallationID: 77, RepositoryID: repository, DisplayName: "acme/config", CloneURL: url, Branch: "main"}
		if repository != "4242" {
			grant.DisplayName = "acme/" + repository
		}
		if byToken {
			grant.InstallationID, grant.SealedToken = 0, []byte("sealed "+repository)
		}
		return grant, nil
	})
	for _, user := range []string{member, outsider} {
		if err := service.ConnectTeamRepository(ctx, user, team, "4242", ""); !errors.Is(err, ErrAssignmentForbidden) {
			t.Fatalf("%s connected a repository: %v", user, err)
		}
		if _, err := service.TeamRepositories(ctx, user, team); !errors.Is(err, ErrAssignmentForbidden) {
			t.Fatalf("%s read the repositories: %v", user, err)
		}
		if err := service.DisconnectTeamRepository(ctx, user, team, "4242"); !errors.Is(err, ErrAssignmentForbidden) {
			t.Fatalf("%s removed a repository: %v", user, err)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("GitHub was asked for %v", asked)
	}
	if err := service.ConnectTeamRepository(ctx, admin, team, "4242", ""); err != nil {
		t.Fatal(err)
	}
	// Connected is not given: only the policy decides which machines use it.
	if rule, err := service.MachineRule(ctx, member, machine); err != nil || rule.RepositoryID != "" {
		t.Fatalf("a machine without a rule got %+v %v", rule, err)
	}
	giveTeamConfigRepository(t, store, team, admin, member, url, `,"allow_other_repository":false`, machine)

	now := time.Now().UTC().Truncate(time.Second)
	signer, err := mint.New([]mint.Key{{ID: "team-config", PrivateKey: ed25519.NewKeyFromSeed([]byte(strings.Repeat("t", ed25519.SeedSize)))}}, "team-config", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const encryptionKey = "team-config-credential-encryption-key"
	enrollment := NewEnrollmentService(store, signer, nil, "https://api.example.test", encryptionKey)
	enrollment.clock = func() time.Time { return now }
	grant, err := enrollment.Issue(ctx, member, "team-config-"+suffix, environment, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := enrollment.Exchange(ctx, grant.Credential, key.Public().(ed25519.PublicKey))
	if err != nil {
		t.Fatal(err)
	}

	if unnamed, err := service.ConnectRepository(ctx, member, "git", "git@git.example.test:me/notes.git", ""); err != nil || unnamed.DisplayName != "notes" {
		t.Fatalf("a repository added without a name: %q %v", unnamed.DisplayName, err)
	}
	own, err := service.ConnectRepository(ctx, member, "git", "https://git.example.test/me/dotfiles.git", "Mine")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := assignConfigTestProjection(service, ctx, member, machine, own.ID, ConfigModePullOnly, "", 0); !errors.Is(err, ErrAssignmentRepositoryRefused) {
		t.Fatalf("another repository under allow_other_repository false: %v", err)
	}
	rule, err := service.MachineRule(ctx, member, machine)
	if err != nil || rule.RepositoryID == "" || rule.AllowOtherRepository || !rule.ReadOnly {
		t.Fatalf("rule=%+v err=%v", rule, err)
	}
	for _, mode := range []string{ConfigModeBidirectional, ConfigModePushOnly} {
		if _, err := assignConfigTestProjection(service, ctx, member, machine, rule.RepositoryID, mode, "", 0); !errors.Is(err, ErrAssignmentTeamReadOnly) {
			t.Fatalf("%s into the team's repository: %v", mode, err)
		}
	}
	assignment := applyConfigRule(t, service, member, machine)
	if assignment.AdoptedTeamID.String != team || assignment.ConsentState != "pending" {
		t.Fatalf("assignment=%+v", assignment)
	}
	if _, err := service.AcceptConsent(ctx, member, machine, "warning", assignment.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Assignment(workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team}), member, machine); err != nil {
		t.Fatalf("read in the team: %v", err)
	}

	issued, answer := 0, error(nil)
	leases := NewConfigLeaseService(store, nil)
	leases.ConfigureAuthentication(enrollment, signer, "https://api.example.test", "warning")
	leases.clock = func() time.Time { return now }
	credentials := NewConfigCredentialService(store, signer, "https://api.example.test", encryptionKey)
	credentials.clock = leases.clock
	credentials.SetWarningRevision("warning")
	sealedToken := func(sealed []byte, repository string) {
		issued++
		if !byToken || string(sealed) != "sealed 4242" || repository != "4242" {
			t.Errorf("the token %q was used for repository %s", sealed, repository)
		}
	}
	access := NewConfigRepositoryAccessService(store, leases, ConfigRepositoryAccessIssuerFuncs{
		IssueTeamToken: func(_ context.Context, sealed []byte, repository string) (ScopedRepositoryCredential, error) {
			sealedToken(sealed, repository)
			return ScopedRepositoryCredential{Token: "installation-token", ExpiresAt: now.Add(15 * time.Minute)}, answer
		},
		ReadTeamShared: func(_ context.Context, sealed []byte, repository, branch string) (*configsync.SharedFile, error) {
			sealedToken(sealed, repository)
			if branch != "main" {
				t.Errorf("read branch %q", branch)
			}
			return &configsync.SharedFile{Revision: "head"}, answer
		},
		Issue: func(context.Context, string, string, string, string) (ScopedRepositoryCredential, error) {
			t.Error("a person's own GitHub connection was used for the team's repository")
			return ScopedRepositoryCredential{}, ErrConfigRepositoryUnreachable
		},
		IssueTeam: func(_ context.Context, installation int64, repository string) (ScopedRepositoryCredential, error) {
			issued++
			if byToken || installation != 77 || repository != "4242" {
				t.Errorf("token for installation %d repository %s", installation, repository)
			}
			return ScopedRepositoryCredential{Token: "installation-token", ExpiresAt: now.Add(15 * time.Minute)}, answer
		},
	}, encryptionKey)
	access.clock = leases.clock
	body, operation := []byte(`{}`), 0
	proofFor := func(id, path string) []byte {
		sum := sha256.Sum256(body)
		payload, _ := json.Marshal(HelperProofClaims{HelperID: identity.HelperID, EnvironmentID: environment, OperationID: id, Nonce: proofTestNonce(), Method: "POST", Path: path, BodySHA256: base64.RawURLEncoding.EncodeToString(sum[:]), IssuedAt: now, ExpiresAt: now.Add(time.Minute)})
		proof, _ := json.Marshal(helperProofEnvelope{Algorithm: "EdDSA", Payload: base64.RawURLEncoding.EncodeToString(payload), Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, payload))})
		return proof
	}
	// machineIssue is what a syncing machine does: a config credential for its assignment, then repository access.
	machineIssue := func(direction string) (ConfigRepositoryAccess, error) {
		t.Helper()
		operation++
		id := fmt.Sprintf("team-access-%s-%d", suffix, operation)
		credential, err := credentials.Issue(ctx, identity.Credential, proofFor(id+"-credential", "/v1/config/credentials"), body, "POST", "/v1/config/credentials")
		if err != nil {
			return ConfigRepositoryAccess{}, err
		}
		return access.Issue(ctx, identity.Credential, credential.Credential, proofFor(id, "/v1/config/repository-access"), body, "POST", "/v1/config/repository-access", id, direction)
	}
	works := func(when string) {
		t.Helper()
		before := issued
		got, err := machineIssue("")
		if err != nil || got.Password != "installation-token" || got.CloneURL != url || got.Capability != "repository_contents_read" {
			t.Fatalf("%s: capability=%q url=%q err=%v", when, got.Capability, got.CloneURL, err)
		}
		if read, err := access.IssueReadAccess(ctx, member, rule.RepositoryID, ""); err != nil || (read.SharedConfig != nil) != byToken || (read.Password == "installation-token") == byToken || byToken && read.Password+read.Username != "" {
			t.Fatalf("%s: read access, the token included=%t, %v", when, read.Password != "", err)
		}
		if issued != before+2 {
			t.Fatalf("%s: %d tokens for two requests", when, issued-before)
		}
	}
	refused := func(when string, want error) {
		t.Helper()
		before := issued
		if _, err := machineIssue(""); want != nil && !errors.Is(err, want) || err == nil {
			t.Fatalf("%s: the machine got %v", when, err)
		}
		if _, err := access.IssueReadAccess(ctx, member, rule.RepositoryID, ""); err == nil {
			t.Fatalf("%s: read access was given", when)
		}
		if issued != before {
			t.Fatalf("%s: a token was made", when)
		}
	}
	works("applied")
	runtimeCredential, err := credentials.Issue(ctx, identity.Credential, proofFor("runtime-credential-"+suffix, "/v1/config/credentials"), body, "POST", "/v1/config/credentials")
	if err != nil {
		t.Fatal(err)
	}
	if descriptor, err := NewConfigRuntimeService(store, leases, config.ConfigSync{}).Get(ctx, identity.Credential, runtimeCredential.Credential, proofFor("runtime-"+suffix, "/v1/config/runtime"), body, "POST", "/v1/config/runtime"); err != nil || !descriptor.ReadOnly || descriptor.TeamPolicy {
		t.Fatalf("the machine is not told that the repository is read only: read_only=%v team_policy=%v %v", descriptor.ReadOnly, descriptor.TeamPolicy, err)
	}
	if _, err := machineIssue("push"); err == nil {
		t.Fatal("the machine got write access to the team's repository")
	}
	if _, err := access.IssueReadAccess(ctx, outsider, rule.RepositoryID, ""); err == nil {
		t.Fatal("another account read the repository")
	}

	// GitHub's final no ends the connection for everyone to see; the next yes, or connecting again, repairs it.
	state := func() TeamConfigRepository {
		t.Helper()
		items, err := service.TeamRepositories(ctx, owner, team)
		if err != nil || len(items) != 1 {
			t.Fatalf("repositories=%+v err=%v", items, err)
		}
		return items[0]
	}
	if got := state(); got.State != "connected" || got.MachineCount != 1 || got.ConnectedBy == "" {
		t.Fatalf("listed %+v", got)
	}
	answer = errors.New("github did not answer")
	if _, err := machineIssue(""); !errors.Is(err, ErrConfigRepositoryAccessUncertain) || state().State != "connected" {
		t.Fatalf("an outage ended the connection: %v", err)
	}
	answer = ErrConfigRepositoryUnreachable
	if _, err := machineIssue(""); !errors.Is(err, ErrConfigRepositoryUnreachable) || state().State != "ended" {
		t.Fatalf("uninstalled app: %v", err)
	}
	answer = nil
	if err := service.ConnectTeamRepository(ctx, owner, team, "4242", ""); err != nil || state().State != "connected" {
		t.Fatalf("connecting again: %v", err)
	}
	works("connected again")

	// Connections that ended take no place; live ones do.
	exec(`INSERT INTO paperboat.team_config_repositories(team_id,external_repository_id,installation_id,display_name,clone_url,default_branch,connected_by,ended_at)
 SELECT $1,(1000000+g)::text,77,'acme/full',$3,'main',$2,now() FROM generate_series(1,$4::int) g`, team, owner, url, maxTeamConfigRepositories)
	if err := service.ConnectTeamRepository(ctx, owner, team, "4343", ""); err != nil {
		t.Fatalf("connecting beside ended connections: %v", err)
	}
	exec(`UPDATE paperboat.team_config_repositories SET ended_at=NULL WHERE team_id=$1`, team)
	if err := service.ConnectTeamRepository(ctx, owner, team, "4444", ""); !errors.Is(err, ErrTeamRepositoryLimit) {
		t.Fatalf("one over the limit: %v", err)
	}
	exec(`DELETE FROM paperboat.team_config_repositories WHERE team_id=$1 AND external_repository_id<>'4242'`, team)

	// The person who connected it leaves: the team keeps it.
	exec(`UPDATE paperboat.team_config_repositories SET connected_by=$2 WHERE team_id=$1`, team, admin)
	exec(`DELETE FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2`, team, admin)
	exec(`DELETE FROM paperboat.team_operations WHERE account_id=$1`, admin)
	exec(`DELETE FROM paperboat.users WHERE id=$1`, admin)
	works("after the person who connected it left")

	// A credential made a moment ago is not handed out again once the policy says no.
	credential, err := credentials.Issue(ctx, identity.Credential, proofFor("replay-credential-"+suffix, "/v1/config/credentials"), body, "POST", "/v1/config/credentials")
	if err != nil {
		t.Fatal(err)
	}
	replay := func() (ConfigRepositoryAccess, error) {
		id := "team-replay-" + suffix
		return access.Issue(ctx, identity.Credential, credential.Credential, proofFor(id, "/v1/config/repository-access"), body, "POST", "/v1/config/repository-access", id, "")
	}
	for range 2 {
		if got, err := replay(); err != nil || got.Password == "" {
			t.Fatalf("replay: %v", err)
		}
	}
	giveTeamConfigRepository(t, store, team, owner, member, "https://git.example.test/acme/other.git", "", machine)
	if got, err := replay(); !errors.Is(err, ErrAssignmentRepositoryRefused) || got.Password != "" {
		t.Fatalf("replay after the policy changed: %v", err)
	}

	// The rule, the machine's place in the team and the connection each end it at the next request.
	giveTeamConfigRepository(t, store, team, owner, member, "https://git.example.test/acme/other.git", "", machine)
	refused("the rule names another repository", ErrAssignmentRepositoryRefused)
	giveTeamConfigRepository(t, store, team, owner, member, url, "", machine)
	works("the rule again")
	chosen, err := assignConfigTestProjection(service, ctx, member, machine, own.ID, ConfigModePullOnly, "", mustAssignment(t, service, member, machine).Version)
	if err != nil {
		t.Fatalf("another repository where the policy allows it: %v", err)
	}
	if _, err := service.AcceptConsent(ctx, member, machine, "warning", chosen.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := machineIssue(""); errors.Is(err, ErrAssignmentRepositoryRefused) {
		t.Fatalf("the machine's other repository where the policy allows it: %v", err)
	}

	// A sign-in that ran out does not free the machine from "only this repository", and does not give the team's either.
	giveTeamConfigRepository(t, store, team, owner, member, url, `,"allow_other_repository":false`, machine)
	exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, team)
	for _, signedIn := range []string{"2 hours", "0 hours"} {
		exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-$3::interval WHERE team_id=$1 AND account_id=$2`, team, member, signedIn)
		version := mustAssignment(t, service, member, machine).Version
		if _, err := machineIssue(""); !errors.Is(err, ErrAssignmentRepositoryRefused) {
			t.Errorf("signed in %s ago, the machine's credential for another repository: %v", signedIn, err)
		}
		if _, err := assignConfigTestProjection(service, ctx, member, machine, own.ID, ConfigModePullOnly, "", version); !errors.Is(err, ErrAssignmentRepositoryRefused) {
			t.Errorf("signed in %s ago, another repository: %v", signedIn, err)
		}
		if signedIn == "0 hours" {
			continue
		}
		if _, err := assignConfigTestProjection(service, ctx, member, machine, rule.RepositoryID, ConfigModePullOnly, "", version); !errors.Is(err, workspace.ErrSSORequired) {
			t.Errorf("the team's repository without the sign-in: %v", err)
		}
		if _, err := service.MachineRule(ctx, member, machine); !errors.Is(err, workspace.ErrSSORequired) {
			t.Errorf("the team's rule without the sign-in: %v", err)
		}
	}
	exec(`UPDATE paperboat.teams SET sso_required=false WHERE team_id=$1`, team)
	giveTeamConfigRepository(t, store, team, owner, member, url, "", machine)
	assignment = applyConfigRule(t, service, member, machine)
	if _, err := service.AcceptConsent(ctx, member, machine, "warning", assignment.Version); err != nil {
		t.Fatal(err)
	}
	works("back on the rule")

	// A conflict of the team's repository asks for the sign-in, but not where signing in would not help.
	conflicts := NewConfigConflictService(store, nil, nil)
	resolve := func(when string, want error) {
		t.Helper()
		if _, err := conflicts.Request(ctx, member, environment, 1, ConfigConflictResolution{Path: ".bashrc", ConflictRevision: strings.Repeat("a", 64), ExpectedRemoteRevision: "head", Scope: "path", Action: "keep_remote"}); !errors.Is(err, want) {
			t.Errorf("a conflict, %s: %v", when, err)
		}
	}
	resolve("no sign-in needed", ErrConfigConflictResolutionStale)
	exec(`UPDATE paperboat.teams SET sso_required=true WHERE team_id=$1`, team)
	exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-interval '2 hours' WHERE team_id=$1 AND account_id=$2`, team, member)
	resolve("sign-in due", workspace.ErrSSORequired)
	exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, team)
	resolve("sign-in due in a suspended team", ErrAssignmentForbidden)
	exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL,sso_required=false WHERE team_id=$1`, team)
	exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=$1 AND resource_id=$2`, team, machine)
	refused("the machine left the team", nil)
	exec(`UPDATE paperboat.team_resource_bindings SET active=true WHERE team_id=$1 AND resource_id=$2`, team, machine)
	works("the machine is back")

	// The server gets a GitHub App, or loses it: connecting the same repository the other way is all it takes. The machine
	// keeps its assignment and consent, and the credential of the way before is gone.
	before := mustAssignment(t, service, member, machine)
	if state().AccessToken != byToken {
		t.Fatalf("listed %+v", state())
	}
	exec(`UPDATE paperboat.team_config_repositories SET app_removed=true WHERE team_id=$1`, team)
	if got := state(); got.State != "sign_in_changed" {
		t.Fatalf("its app was removed: %+v", got)
	}
	byToken = !byToken
	if err := service.ConnectTeamRepository(ctx, owner, team, "4242", ""); err != nil {
		t.Fatal(err)
	}
	if got := state(); got.AccessToken != byToken || got.State != "connected" || got.MachineCount != 1 {
		t.Fatalf("connected the other way: %+v", got)
	}
	if after := mustAssignment(t, service, member, machine); after.ID != before.ID || after.Version != before.Version || after.RepositoryID != before.RepositoryID {
		t.Fatalf("the assignment changed: %+v", after)
	}
	works("connected the other way")
	var credentialsLeft int
	if err := store.SQL().QueryRowContext(ctx, `SELECT num_nonnulls(installation_id,token_ciphertext) FROM paperboat.team_config_repositories WHERE team_id=$1`, team).Scan(&credentialsLeft); err != nil || credentialsLeft != 1 {
		t.Fatalf("credentials kept=%d err=%v", credentialsLeft, err)
	}

	if err := service.DisconnectTeamRepository(ctx, owner, team, "4242"); err != nil {
		t.Fatal(err)
	}
	if err := service.DisconnectTeamRepository(ctx, owner, team, "4242"); err != nil {
		t.Fatalf("removing it twice: %v", err)
	}
	refused("removed", nil)
	if current := mustAssignment(t, service, member, machine); !current.RevokedAt.Valid {
		t.Fatalf("assignment after removal: %+v", current)
	}
	var live int
	if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.control_config_credentials WHERE environment_id=$1 AND revoked_at IS NULL)
 +(SELECT count(*) FROM paperboat.control_config_repository_access_operations WHERE environment_id=$1 AND state='issued')`, environment).Scan(&live); err != nil || live != 0 {
		t.Fatalf("credentials left after removal=%d err=%v", live, err)
	}
	var events int
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE resource_id=$1 AND event_type IN ('config.team_repository_connected','config.team_repository_disconnected')`, team).Scan(&events); err != nil || events != 5 { // 4242 connected three times and removed, 4343 connected
		t.Fatalf("audit events=%d err=%v", events, err)
	}
}

func mustAssignment(t *testing.T, service *ConfigAssignmentService, user, machine string) dbsqlc.ControlConfigAssignment {
	t.Helper()
	assignment, err := service.Assignment(context.Background(), user, machine)
	if err != nil {
		t.Fatal(err)
	}
	return assignment
}
