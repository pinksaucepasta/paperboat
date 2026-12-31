package teamidentity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail/mailtest"
)

// policyCheck is a team with one machine, whose policy names groups of its provider.
type policyCheck struct {
	t                    *testing.T
	store                *db.DB
	s                    *teams.Service
	team, owner, machine string
}

func newPolicyCheck(t *testing.T, store *db.DB, team, owner string) *policyCheck {
	p := &policyCheck{t: t, store: store, s: teams.NewService(store), team: team, owner: owner, machine: "um_" + team}
	p.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$1,'db1','linux','amd64','/w','online','occupied',true)`, p.machine, owner)
	p.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'machine',$2,$3,true,1)`, team, p.machine, owner)
	return p
}

func (p *policyCheck) exec(q string, args ...any) {
	p.t.Helper()
	if _, err := p.store.SQL().ExecContext(context.Background(), q, args...); err != nil {
		p.t.Fatal(err)
	}
}

func (p *policyCheck) view() teams.PolicyView {
	p.t.Helper()
	v, err := p.s.Policy(context.Background(), p.owner, p.team, 0)
	if err != nil {
		p.t.Fatal(err)
	}
	return v
}

func (p *policyCheck) save(source string) error {
	p.t.Helper()
	ctx := context.Background()
	r := teams.PolicySaveRequest{Policy: source, ExpectedVersion: p.view().Version}
	_, err := p.s.SavePolicy(ctx, p.owner, p.team, r)
	var unconfirmed *teams.PolicyUnconfirmedError
	if errors.As(err, &unconfirmed) {
		r.Confirm = unconfirmed.Confirm
		_, err = p.s.SavePolicy(ctx, p.owner, p.team, r)
	}
	return err
}

func (p *policyCheck) saved(source string) {
	p.t.Helper()
	if err := p.save(source); err != nil {
		p.t.Fatalf("%v\n%s", err, source)
	}
}

// may asks what enforces, and that the explanation says the same.
func (p *policyCheck) may(when, account, capability string, want bool) {
	p.t.Helper()
	ctx := context.Background()
	var got bool
	if err := p.store.SQL().QueryRowContext(ctx, `SELECT paperboat.team_machine_capability_allowed($1,$2,$3,$4)`, account, p.team, p.machine, capability).Scan(&got); err != nil || got != want {
		p.t.Fatalf("%s: %s of %s is %v (%v), want %v", when, capability, account, got, err, want)
	}
	var email string
	var member bool
	if err := p.store.SQL().QueryRowContext(ctx, `SELECT primary_email,EXISTS(SELECT 1 FROM paperboat.team_members WHERE team_id=$2 AND account_id=$1 AND active) FROM paperboat.users WHERE id=$1`, account, p.team).Scan(&email, &member); err != nil {
		p.t.Fatal(err)
	}
	if !member {
		return
	}
	out, err := p.s.ExplainPolicy(ctx, p.owner, p.team, teams.PolicyExplainRequest{Src: "user:" + email, Dst: "machine:db1", Action: capability})
	if err != nil || out.Decision == nil || out.Decision.Allowed != want {
		p.t.Fatalf("%s: the explanation of %s for %s: %+v %v, want %v", when, capability, account, out.Decision, err, want)
	}
}

// refusedFor is the code a save is refused with.
func (p *policyCheck) refusedFor(what, source, code string) {
	p.t.Helper()
	var invalid *teams.PolicyInvalidError
	if err := p.save(source); !errors.As(err, &invalid) || invalid.Errors[0].Code != code {
		p.t.Fatalf("%s: %v, want %s", what, err, code)
	}
}

// A group that the directory sent gives and denies access by its name, and follows the directory at once.
func TestPostgresPolicyNamesGroupsOfTheDirectory(t *testing.T) {
	store := testStore(t)
	f := newSCIMFixture(t, store, "policy")
	t.Cleanup(mailtest.On(t, store))
	ann, bob := "scim_ann_"+f.x, "scim_bob_"+f.x
	f.connected(ann, "ann@"+f.domain)
	f.connected(bob, "bob@"+f.domain)
	annID, bobID := f.user("ann@"+f.domain), f.user("bob@"+f.domain)
	group := func(name string) string {
		return f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"`+name+`"}`)["id"].(string)
	}
	member := func(op, group, id string) {
		t.Helper()
		f.want(204, "PATCH", "/Groups/"+group, patch(`{"op":"`+op+`","path":"members","value":[{"value":"`+id+`"}]}`))
	}
	builders, interns := group("Eng Team"), group("interns")
	member("add", interns, bobID)
	f.sync()
	p := newPolicyCheck(t, store, f.team, f.owner)

	p.refusedFor("a group nobody has", `{"rules":[{"src":["group:Nobody@`+f.domain+`"],"dst":["machine:db1"],"allow":["exec"]}]}`, "unknown_group")
	p.refusedFor("a domain of somebody else", `{"rules":[{"src":["group:Eng Team@else.test"],"dst":["machine:db1"],"allow":["exec"]}]}`, "unknown_group")
	file := `{
  // builders build
  "rules": [
    {"src": ["group:Eng Team@` + f.domain + `"], "dst": ["machine:db1"], "allow": ["exec", "files"]},
    {"src": ["group:interns@` + f.domain + `"], "dst": ["machine:db1"], "deny": ["files"]}]}`
	p.saved(file)
	version := p.view().Version
	if v := p.view(); v.Policy != file || !strings.Contains(strings.Join(v.Names.Groups, " "), "group:Eng Team@"+f.domain) {
		t.Fatalf("read again: %s\nnames %v", v.Policy, v.Names.Groups)
	}
	p.may("in no group", ann, "exec", false)

	member("add", builders, annID)
	f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES('cli_'||$1::text,$1,'client','l','desktop','test',ARRAY['machines:connect'],'active',now(),now())`, ann)
	f.exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,state,helper_terminal_session_id,capabilities,operation_id,team_id)
	 VALUES('control_plane_signed',$1::text,$2,$3,$2,'cli_'||$3,'',now()+interval '1 hour','active','h_'||$1,ARRAY['exec'],'op_'||$1,$4)`, "session_"+f.x, p.machine, ann, f.team)
	open := func() int {
		return f.count(`SELECT count(*) FROM paperboat.user_machine_access_sessions WHERE id=$1 AND state='active' AND revoked_at IS NULL`, "session_"+f.x)
	}
	member("add", builders, bobID)
	p.may("added at the provider", ann, "exec", true)
	p.may("added at the provider", ann, "files", true)
	p.may("in both", bob, "exec", true)
	p.may("in both", bob, "files", false)
	if open() != 1 {
		t.Fatal("somebody else in her group ended her connection")
	}
	member("remove", builders, annID)
	p.may("taken out at the provider", ann, "exec", false)
	if open() != 0 {
		t.Fatal("her open connection goes on")
	}
	if got := p.view().Version; got != version {
		t.Fatalf("other people in a group made version %d of %d", got, version)
	}

	// A rename keeps the rule with the group; a new one with the old name gets nothing.
	f.want(204, "PATCH", "/Groups/"+builders, patch(`{"op":"replace","path":"displayName","value":"Builders"}`))
	other := group("Eng Team")
	member("add", other, annID)
	p.may("renamed", bob, "exec", true)
	p.may("in another group with the old name", ann, "exec", false)
	if v := p.view(); v.Version != version+1 || !strings.Contains(v.Policy, "group:Builders@"+f.domain) || strings.Contains(v.Policy, "Eng Team") || !strings.Contains(v.Policy, "// builders build") {
		t.Fatalf("after the rename: version %d %s", v.Version, v.Policy)
	}

	// Deleted: what it gave ends, what it was denied does not, and the admins hear of each once.
	f.want(204, "DELETE", "/Groups/"+interns, "")
	p.may("the denied group is gone", bob, "files", false)
	p.may("the denied group is gone", bob, "exec", true)
	f.sync()
	p.may("synced again", bob, "files", false)
	bell, _ := told(f.count, f.owner, "A group in your access policy is gone")
	if mails := f.count(`SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE mail_id LIKE 'policy-group:'||$1||':%'`, f.team); bell != 1 || mails != 1 {
		t.Fatalf("%d in the bell, %d mails", bell, mails)
	}
	p.refusedFor("saved with a group that is gone", strings.Replace(p.view().Policy, "builders build", "builders", 1), "unknown_group")
	f.want(204, "DELETE", "/Groups/"+builders, "")
	p.may("the allowed group is gone", bob, "exec", false)

	// Taken out of the file the deny ends too, and a group somebody is still denied by must not become empty unheard.
	p.saved(`{"rules":[{"src":["role:member"],"dst":["machine:db1"],"allow":["files"]},{"src":["group:Eng Team@` + f.domain + `"],"dst":["machine:db1"],"deny":["files"]}]}`)
	p.may("in the denied group", ann, "files", false)
	p.may("no longer denied", bob, "files", true)
	member("remove", other, annID)
	p.may("out of the denied group", ann, "files", true)
	if bell, _ := told(f.count, f.owner, "A group in your access policy is empty"); bell != 1 {
		t.Fatalf("%d notices of an empty group", bell)
	}

	// Directory off: the same as if all groups were deleted.
	member("add", other, annID)
	p.may("in it again", ann, "files", false)
	if _, err := f.s.StopSCIM(context.Background(), f.owner, f.team); err != nil {
		t.Fatal(err)
	}
	p.may("the directory is off", ann, "files", false)
	if bell, _ := told(f.count, f.owner, "A group in your access policy is gone"); bell < 2 {
		t.Fatalf("%d notices after the directory went", bell)
	}
}

// Groups that the provider names at sign-in count from each person's next sign-in.
func TestPostgresPolicyNamesGroupsOfTheSignIn(t *testing.T) {
	c := newCompany(t).live()
	c.maps(map[string]string{"Everybody": "member"})
	ada := c.in("ada", []string{"Everybody", "Sales & Co"})
	bea := c.in("bea", []string{"Everybody"})
	p := newPolicyCheck(t, c.db, c.team, c.owner)
	p.saved(`{"rules":[{"src":["group:Sales & Co@` + c.domain + `"],"dst":["machine:db1"],"allow":["exec"]}]}`)
	p.may("in the group", ada, "exec", true)
	p.may("not in it", bea, "exec", false)
	c.in("bea", []string{"Everybody", "Sales & Co"})
	p.may("in it at the next sign-in", bea, "exec", true)
	c.in("ada", []string{"Everybody"})
	p.may("no longer in it", ada, "exec", false)
	c.in("bea", []string{"Everybody"})
	p.may("nobody is", bea, "exec", false)
	c.in("ada", []string{"Everybody", "Sales & Co"})
	p.may("somebody is again", ada, "exec", true)
	if !strings.Contains(p.view().Policy, "group:Sales & Co@"+c.domain) {
		t.Fatalf("the file: %s", p.view().Policy)
	}
}

// A deny on a provider's group holds for members whom the directory did not bring, and for new ones from their first moment.
func TestPostgresPolicyDeniesWhoeverIsInTheGroup(t *testing.T) {
	store := testStore(t)
	f := newSCIMFixture(t, store, "denied")
	ctx := context.Background()
	f.exec(`UPDATE paperboat.teams SET directory_mapped_only=true WHERE team_id=$1`, f.team)
	group := func(name string, people ...string) string {
		id := f.want(201, "POST", "/Groups", `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"displayName":"`+name+`"}`)["id"].(string)
		for _, who := range people {
			f.want(204, "PATCH", "/Groups/"+id, patch(`{"op":"add","path":"members","value":[{"value":"`+who+`"}]}`))
		}
		return id
	}
	hand, asked, brought := "scim_hand_"+f.x, "scim_asked_"+f.x, "scim_brought_"+f.x
	f.person(hand, "hand@"+f.domain)
	f.person(asked, "asked@"+f.domain)
	f.connected(brought, "brought@"+f.domain)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.team, hand)
	broughtID := f.user("brought@" + f.domain)
	group("interns", f.user("hand@"+f.domain), f.user("asked@"+f.domain), broughtID)
	staff := group("staff")
	f.maps(staff, "member")
	f.sync()
	p := newPolicyCheck(t, store, f.team, f.owner)
	p.saved(`{"rules":[{"src":["role:member"],"dst":["machine:db1"],"allow":["exec","files"]},{"src":["group:interns@` + f.domain + `"],"dst":["machine:db1"],"deny":["files"]}]}`)
	p.may("invited by hand, in no mapped group", hand, "exec", true)
	p.may("invited by hand, in no mapped group", hand, "files", false)

	f.exec(`INSERT INTO paperboat.team_invitations(invitation_id,team_id,recipient_email,created_by,expires_at,role) VALUES('invitation_'||$1::text,$2,$3,$4,now()+interval '1 day','member')`, f.x, f.team, "asked@"+f.domain, f.owner)
	if _, err := teams.NewService(store).Accept(ctx, asked, "invitation_"+f.x, teams.AcceptRequest{OperationID: "op_asked_" + f.x}); err != nil {
		t.Fatal(err)
	}
	p.may("just accepted an invitation", asked, "exec", true)
	p.may("just accepted an invitation", asked, "files", false)

	f.want(204, "PATCH", "/Groups/"+staff, patch(`{"op":"add","path":"members","value":[{"value":"`+broughtID+`"}]}`))
	if err := f.s.admitSCIM(ctx, f.team); err != nil { // without the end of the sync
		t.Fatal(err)
	}
	p.may("just brought by the directory", brought, "exec", true)
	p.may("just brought by the directory", brought, "files", false)
}

// Another provider, or no company sign-in for a while, takes nobody out of a group that a deny is about; their next sign-in may.
func TestPostgresPolicyDenyOutlivesAnotherProvider(t *testing.T) {
	c := newCompany(t).live()
	c.maps(map[string]string{"Everybody": "member"})
	ada := c.in("ada", []string{"Everybody", "interns"})
	p := newPolicyCheck(t, c.db, c.team, c.owner)
	p.saved(`{"rules":[{"src":["role:member"],"dst":["machine:db1"],"allow":["exec","files"]},{"src":["group:interns@` + c.domain + `"],"dst":["machine:db1"],"deny":["files"]}]}`)
	p.may("in the group", ada, "files", false)
	c.swap(c.owner)
	c.is(true, "nobody is connected to the new provider", `SELECT NOT EXISTS(SELECT 1 FROM paperboat.team_company_identities WHERE team_id=$1 AND account_id=$2)`, c.team, ada)
	p.may("another provider", ada, "files", false)
	p.may("another provider", ada, "exec", true)
	c.exec(`INSERT INTO paperboat.team_company_identities(team_id,issuer,subject,account_id,email,work) VALUES($1,'https://new.example.test','ada',$2,'ada@'||$3::text,true)`, c.team, ada, c.domain)
	follow := func() {
		t.Helper()
		if err := c.db.InTx(c.ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := teams.LockFor(ctx, tx, c.team); err != nil {
				return err
			}
			return c.groupsChangedTx(ctx, tx, c.team)
		}); err != nil {
			t.Fatal(err)
		}
	}
	follow()
	p.may("signed in there while it did not answer for groups", ada, "files", false)
	c.exec(`UPDATE paperboat.team_company_identities SET groups_state='known' WHERE team_id=$1 AND account_id=$2`, c.team, ada)
	follow()
	p.may("signed in there without the group", ada, "files", true)
}

// says signs somebody in whose provider answers with these claims beside who they are, and with info at its user information.
func (c *company) says(who string, claims, info map[string]any) string {
	c.t.Helper()
	c.person("subject-"+who, who+c.x+"@"+c.domain)
	for name, value := range claims {
		c.issuer.Claims[name] = value
	}
	c.issuer.UserInfo, c.issuer.Info = "", info
	if info != nil {
		c.issuer.UserInfo = c.issuer.URL + "/userinfo"
	}
	c.company.OIDC = &oidclogin.Client{HTTP: c.issuer.Client(), Key: companyKey} // reads the discovery document anew
	out, err := c.signIn("")
	if err != nil || out.Session == nil {
		c.t.Fatalf("%s: %+v %v", who, out, err)
	}
	return out.Session.UserID
}

// denied is whether a member may not reach the files of machine.
func (c *company) denied(when, machine, account string, want bool) {
	c.t.Helper()
	c.is(!want, when, `SELECT paperboat.team_machine_capability_allowed($1,$2,$3,'files')`, account, c.team, machine)
}

// A deny on the machines that a group added holds for those of somebody whose groups are left out: also for one they add later,
// and after they left the team.
func TestPostgresPolicyDeniesMachinesOfWhoseGroupsAreLeftOut(t *testing.T) {
	c := newCompany(t).live()
	c.maps(map[string]string{"interns": "member"})
	c.in("ada", []string{"interns"})
	c.invite("bea" + c.x + "@" + c.domain)
	bea := c.says("bea", leftOut, nil)
	p := newPolicyCheck(t, c.db, c.team, c.owner)
	p.saved(`{"rules":[{"src":["role:member"],"dst":["machine:*"],"allow":["files"]},{"src":["role:member"],"dst":["added-by:group:interns@` + c.domain + `"],"deny":["files"]}]}`)
	theirs := "um_bea_" + c.x
	c.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,owner_team_id) VALUES($1,$2,$1,'beas','linux','amd64','/w','online','occupied',true,$3)`, theirs, bea, c.team)
	c.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'machine',$2,$3,true,1)`, c.team, theirs, c.owner)
	c.denied("a machine of somebody else", p.machine, c.owner, false)
	c.denied("added after the sign-in", theirs, c.owner, true)
	p.saved(strings.Replace(p.view().Policy, "{", "{ ", 1))
	c.denied("saved again", theirs, c.owner, true)
	if err := c.db.InTx(c.ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, c.team); err != nil {
			return err
		}
		return teams.RemoveMemberTx(ctx, tx, c.team, bea)
	}); err != nil {
		t.Fatal(err)
	}
	c.denied("they left", theirs, c.owner, true)
	c.denied("they left", p.machine, c.owner, false)
	if !strings.Contains(p.view().Policy, `"added-by:user:bea`) {
		t.Fatalf("the file does not name them: %s", p.view().Policy)
	}
}

// leftOut is what Entra says of somebody in very many groups.
var leftOut = map[string]any{"_claim_names": map[string]string{"groups": "src1"}, "_claim_sources": map[string]any{"src1": map[string]string{"endpoint": "https://graph.example.test"}}}

// denyInterns lets members in but for the files, which people in the group interns do not get.
func (p *policyCheck) denyInterns(domain string) {
	p.t.Helper()
	p.saved(`{"rules":[{"src":["role:member"],"dst":["machine:db1"],"allow":["exec","files"]},{"src":["group:interns@` + domain + `"],"dst":["machine:db1"],"deny":["files"]}]}`)
}

// A provider that is away for a moment, or answers nonsense, says nothing about somebody's groups: what is known stays known, also
// that they are in none.
func TestPostgresPolicyKeepsKnownGroupsWhenTheProviderDoesNotAnswer(t *testing.T) {
	c := newCompany(t).live()
	c.maps(map[string]string{"interns": "member"})
	for _, who := range []string{"ada", "bea"} {
		c.invite(who + c.x + "@" + c.domain)
	}
	ada, bea := c.in("ada", []string{"interns"}), c.in("bea", []string{})
	p := newPolicyCheck(t, c.db, c.team, c.owner)
	p.denyInterns(c.domain)
	for when, answer := range map[string]struct{ claims, info map[string]any }{
		"away":         {nil, map[string]any{"sub": "somebody else"}},
		"not a list":   {map[string]any{"groups": map[string]any{"a": 1}}, nil},
		"not even one": {nil, map[string]any{}},
	} {
		c.says("ada", answer.claims, answer.info)
		c.says("bea", answer.claims, answer.info)
		p.may(when+", known to be in it", ada, "files", false)
		p.may(when+", known to be in none", bea, "files", true)
	}
}

// Entra leaves the groups out for somebody in very many. Older ones then allow nothing, every deny on a group at sign-in is about
// the person, and their membership and role stay.
func TestPostgresPolicyOfWhoseGroupsAreLeftOut(t *testing.T) {
	c := newCompany(t).live()
	c.maps(map[string]string{"IT": "auditor", "interns": "member"})
	c.invite("bea" + c.x + "@" + c.domain)
	ada, bea := c.in("ada", []string{"IT", "Builders"}), c.says("bea", leftOut, nil) // of whom nothing is known
	c.in("cy", []string{"interns"})
	c.has(ada, "auditor")
	c.has(bea, "member")
	p := newPolicyCheck(t, c.db, c.team, c.owner)
	allow := `{"rules":[{"src":["group:Builders@` + c.domain + `"],"dst":["machine:db1"],"allow":["files"]}]}`
	p.saved(allow)
	p.may("in the group", ada, "files", true)
	c.says("ada", leftOut, nil)
	p.may("an allow of an older group", ada, "files", false)
	p.may("an allow", bea, "files", false)
	p.denyInterns(c.domain)
	for _, account := range []string{ada, bea} {
		p.may("a deny", account, "files", false)
		p.may("a deny", account, "exec", true)
	}
	if err := c.syncGroups(c.ctx); err != nil {
		t.Fatal(err)
	}
	c.has(ada, "auditor")
	c.has(bea, "member")
	// Away is not left out either: nothing changes.
	c.says("ada", nil, map[string]any{"sub": "somebody else"})
	p.may("away after that", ada, "files", false)
	c.is(true, "one notice", `SELECT count(*)=1 FROM paperboat.announcements WHERE audience_kind='user' AND audience_value=$1 AND title LIKE 'Your sign-in provider leaves out%'`, c.owner)

	c.in("ada", []string{"IT", "Builders"})
	p.may("the groups are known again", ada, "files", true)
	p.saved(allow)
	p.may("the groups are known again", ada, "files", true)
}

// Whoever saves a policy with a group at sign-in hears of whom nobody knows the groups yet.
func TestPostgresPolicyWarnsOfPeopleWhoseGroupsWereNeverRead(t *testing.T) {
	c := newCompany(t).live()
	early := map[string]string{}
	for i := range 7 {
		who := fmt.Sprintf("p%d", i)
		c.invite(who + c.x + "@" + c.domain)
		early[who] = c.in(who, []string{"interns"})
		c.exec(`UPDATE paperboat.users SET display_name=$2 WHERE id=$1`, early[who], "Person "+who)
	}
	p := newPolicyCheck(t, c.db, c.team, c.owner)
	warned := func(when string, want ...string) {
		t.Helper()
		if got := p.view().Warnings; !slices.Equal(got, want) {
			t.Fatalf("%s: %q, want %q", when, got, want)
		}
	}
	warned("no group is named")
	c.exec(`UPDATE paperboat.team_oidc_providers SET groups_tested=ARRAY['interns'] WHERE team_id=$1`, c.team)
	r := teams.PolicySaveRequest{ExpectedVersion: p.view().Version, Policy: `{"rules":[{"src":["group:interns@` + c.domain + `"],"dst":["machine:db1"],"deny":["files"]},{"src":["role:member"],"dst":["machine:db1"],"allow":["exec","files"]}]}`}
	saved, err := p.s.SavePolicy(c.ctx, c.owner, c.team, r)
	var unconfirmed *teams.PolicyUnconfirmedError
	if errors.As(err, &unconfirmed) {
		r.Confirm = unconfirmed.Confirm
		saved, err = p.s.SavePolicy(c.ctx, c.owner, c.team, r)
	}
	const text = "Not covered until they sign in at your company: "
	want := text + "Person p0, Person p1, Person p2, Person p3, Person p4 and 2 more"
	if err != nil || !slices.Equal(saved.Warnings, []string{want}) {
		t.Fatalf("saved: %q %v", saved.Warnings, err)
	}
	warned("read again", want)
	p.may("never asked", early["p0"], "files", true)
	c.in("p0", []string{"interns"})
	c.in("p1", []string{})
	p.may("signed in again", early["p0"], "files", false)
	warned("two signed in again", text+"Person p2, Person p3, Person p4, Person p5, Person p6")
	// An admin's test asks for groups and counts for them at once.
	p.may("before the test", c.owner, "files", true)
	c.person("owner", "owner@"+c.domain)
	c.issuer.Claims["groups"] = []string{"interns"}
	if _, err = c.test(); err != nil {
		t.Fatal(err)
	}
	p.may("after the test", c.owner, "files", false)
}

// Nobody knows either the groups of who never signed in at the company, or of who signed in last while nothing asked for groups.
func TestPostgresPolicyWarnsOfEverybodyWhoseGroupsAreNotKnown(t *testing.T) {
	c := newCompany(t).live()
	hand := c.account("company_hand_"+c.x, "hand@else.test", true)
	c.member(c.team, hand, "member")
	c.exec(`UPDATE paperboat.users SET display_name='Hand' WHERE id=$1`, hand)
	c.maps(map[string]string{"interns": "member"})
	c.invite("old" + c.x + "@" + c.domain)
	old := c.in("old", []string{"interns"})
	c.exec(`UPDATE paperboat.users SET display_name='Old' WHERE id=$1`, old)
	p := newPolicyCheck(t, c.db, c.team, c.owner)
	p.denyInterns(c.domain)
	warned := func(when string, want ...string) {
		t.Helper()
		if got := p.view().Warnings; !slices.Equal(got, want) {
			t.Fatalf("%s: %q, want %q", when, got, want)
		}
	}
	const text = "Not covered until they sign in at your company: "
	warned("invited by hand, never at the company", text+"Hand")
	c.exec(`UPDATE paperboat.team_oidc_providers SET groups_tested=ARRAY['interns'] WHERE team_id=$1`, c.team)
	p.saved(`{"rules":[]}`)
	c.maps(map[string]string{"interns": ""})
	c.in("old", nil) // nothing asks now
	p.denyInterns(c.domain)
	warned("an answer from before", text+"Hand, Old")
	p.may("an answer from before", old, "files", true)
	c.in("old", []string{"interns"})
	warned("signed in", text+"Hand")
	p.may("signed in", old, "files", false)
}

// Who comes back while the provider leaves the groups out does not get the role of the older ones.
func TestPostgresComingBackWithGroupsLeftOutGivesNoOldRole(t *testing.T) {
	c := newCompany(t).live()
	c.maps(map[string]string{"IT": "admin"})
	ada := c.in("ada", []string{"IT"})
	c.has(ada, "admin")
	c.exec(`UPDATE paperboat.teams SET sso_jit=true WHERE team_id=$1`, c.team)
	c.exec(`UPDATE paperboat.users SET made_by_company=NULL,email_verified=true WHERE id=$1`, ada)
	if err := c.db.InTx(c.ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, c.team); err != nil {
			return err
		}
		return teams.RemoveMemberTx(ctx, tx, c.team, ada)
	}); err != nil {
		t.Fatal(err)
	}
	c.person("subject-ada", "ada"+c.x+"@"+c.domain)
	for name, value := range leftOut {
		c.issuer.Claims[name] = value
	}
	if out, err := c.signIn(ada); err != nil {
		t.Fatalf("back: %+v %v", out, err)
	}
	c.has(ada, "member")
}
