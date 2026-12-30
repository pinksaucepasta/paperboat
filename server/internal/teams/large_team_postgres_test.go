package teams

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

func (f *policyFixture) addMembers(prefix string, count int) {
	f.t.Helper()
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT $1||g,$1||g,$1||g||'@example.test','active' FROM generate_series(1,$2::int) g`, prefix, count)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) SELECT $1,$2||g,1,'member',true FROM generate_series(1,$3::int) g`, f.team, prefix, count)
	f.t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_members WHERE account_id LIKE $1`, prefix+"%")
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id LIKE $1`, prefix+"%")
	})
}

func (f *policyFixture) memberCount() int {
	f.t.Helper()
	var n int
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.team_members WHERE team_id=$1`, f.team).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// A team past the old 128-member cap admits another member (the product limit is 10,000 per team).
func TestPostgresTeamAdmitsMemberPastTheOld128Cap(t *testing.T) {
	f := newPolicyFixture(t)
	f.addMembers(f.team+"_x", 129-f.memberCount())
	if n := f.memberCount(); n != 129 {
		t.Fatalf("fixture: %d members", n)
	}
	err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return capacity(ctx, tx, "someone-new", f.team) })
	if err != nil {
		t.Fatalf("a team of 129 members refused the next one: %v", err)
	}
}

// The per-account limit is unchanged: an account in MaximumTeamsPerAccount teams cannot join one more.
func TestPostgresAccountRefusesTheTeamOverThePerAccountLimit(t *testing.T) {
	f := newPolicyFixture(t)
	prefix := f.team + "_acct"
	joiner := prefix + "_user"
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, joiner)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_members WHERE team_id LIKE $1 OR account_id=$2`, prefix+"%", joiner)
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.teams WHERE team_id LIKE $1`, prefix+"%")
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, joiner)
	})
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) SELECT $1||g,$2,1 FROM generate_series(1,$3::int) g`, prefix+"_t", f.owner, MaximumTeamsPerAccount())
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) SELECT $1||g,$2,1,'member',true FROM generate_series(1,$3::int) g`, prefix+"_t", joiner, MaximumTeamsPerAccount())
	err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return capacity(ctx, tx, joiner, f.team) })
	var limit *LimitError
	if !errors.Is(err, ErrLimit) || !errors.As(err, &limit) || limit.Kind != "team" || limit.Limit != MaximumTeamsPerAccount() {
		t.Fatalf("joining team %d: %v, want a team LimitError of %d", MaximumTeamsPerAccount()+1, err, MaximumTeamsPerAccount())
	}
}

// F21-42 at the 10,000-member target: the team list runs the same statements as for a small team, the member
// pages equal the full read, the team holds exactly MaximumMembers and refuses the next, and a team write is timed.
func TestPostgresTeamAtTenThousandMembers(t *testing.T) {
	if testing.Short() {
		t.Skip("seeds 10,000 members")
	}
	f := newPolicyFixture(t)
	var statements atomic.Int64
	f.store.SetQueryObserver(func(ctx context.Context) (context.Context, func(string)) {
		statements.Add(1)
		return ctx, func(string) {}
	})
	count := func() (int64, int) {
		statements.Store(0)
		out, err := f.service.List(f.ctx, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		return statements.Load(), out[0].MemberCount
	}
	small, _ := count()
	f.addMembers(f.team+"_big", MaximumMembers()-1-f.memberCount())
	large, members := count()
	if members != MaximumMembers()-1 || large != small {
		t.Fatalf("team list with %d members ran %d statements, small team %d", members, large, small)
	}

	var full Team
	if err := f.store.InReadOnlySnapshot(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		full, err = readTxFor(ctx, tx, f.team, "", false, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var paged []Member
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 100 {
			t.Fatal("member pages never end")
		}
		p, err := f.service.Members(f.ctx, f.owner, f.team, "", false, cursor, 200)
		if err != nil {
			t.Fatal(err)
		}
		if p.Count() != len(full.Members) {
			t.Fatalf("page total %d, full read %d", p.Count(), len(full.Members))
		}
		paged = append(paged, p.Items...)
		if p.NextCursor == "" {
			break
		}
		cursor = p.NextCursor
	}
	if len(paged) != len(full.Members) {
		t.Fatalf("paged %d members, full read %d", len(paged), len(full.Members))
	}
	for i := range paged {
		if !reflect.DeepEqual(paged[i], full.Members[i]) {
			t.Fatalf("member %d: paged %+v, full %+v", i, paged[i], full.Members[i])
		}
	}

	// A team write at 10,000 members reads and notifies as much as one of a small team.
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'env',$1,$2)`, f.team, f.owner)
	f.exec(`INSERT INTO paperboat.environment_vault_teams(team_id,key_epoch) VALUES($1,1)`, f.team)
	f.exec(`INSERT INTO paperboat.environment_vault_team_members(team_id,account_id,grant_epoch) VALUES($1,$2,1)`, f.team, f.owner)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_resource_grants WHERE team_id=$1`, f.team)
	})
	var generation uint64
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, f.team).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := f.service.Grant(f.ctx, f.owner, f.team, GrantRequest{OperationID: "large_team_grant", ExpectedGeneration: generation, AccountID: f.member, ResourceKind: "env", ResourceID: f.team, Permission: "read", Active: true}); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	t.Logf("team write (ENV grant) at %d members: %s", members, elapsed)
	// 60-67 ms on a CI runner, 147 ms for the first; it was 1.5 s while every member was read and notified. The bound
	// leaves room for a loaded shared runner with -race.
	if elapsed > 1500*time.Millisecond {
		t.Errorf("team write (ENV grant) at %d members took %s, want under 1.5s", members, elapsed)
	}
	// A membership write (role change) reads only the caller's and the target's member rows.
	if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT generation FROM paperboat.teams WHERE team_id=$1`, f.team).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	out, err := f.service.Mutate(f.ctx, f.owner, f.team, MutationRequest{OperationID: "large_team_role", ExpectedGeneration: generation, Action: "role", AccountID: f.member, Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	elapsed = time.Since(started)
	t.Logf("team write (role) at %d members: %s", members, elapsed)
	// 39-44 ms on a CI runner.
	if elapsed > time.Second {
		t.Errorf("team write (role) at %d members took %s, want under 1s", members, elapsed)
	}
	if out.MemberCount != members || out.Generation != generation+1 {
		t.Errorf("role write answered member_count %d generation %d, want %d and %d", out.MemberCount, out.Generation, members, generation+1)
	}

	f.addMembers(f.team+"_last", 1)
	err = f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return capacity(ctx, tx, "someone-new", f.team) })
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("a team of %d members admitted another: %v", MaximumMembers(), err)
	}
}

// The write read (readForWriteTx) authorizes exactly like the full read for the owner, an admin, a member and a
// non-member, acting on themselves and on each other.
func TestPostgresWriteReadAuthorizesLikeFullRead(t *testing.T) {
	f := newPolicyFixture(t)
	f.exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.team, f.other)
	f.addMembers(f.team+"_pad", 20)
	accounts := []string{f.owner, f.admin, f.member, f.other, "nobody-" + f.team}
	type decision struct {
		Actor  Member
		Err    error
		Target Member
		Found  bool
		Role   string
	}
	decide := func(t0 Team, actor, target string, expected uint64) decision {
		m, err := check(t0, actor, expected)
		tm, found := member(t0, target)
		return decision{m, err, tm, found, viewerRole(t0, actor)}
	}
	err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		full, err := ReadTx(ctx, tx, f.team)
		if err != nil {
			return err
		}
		for _, actor := range accounts {
			for _, target := range append(accounts, "") {
				fast, err := readForWriteTx(ctx, tx, f.team, writeAccounts(actor, MutationRequest{AccountID: target}))
				if err != nil {
					return err
				}
				if fast.MemberCount != full.MemberCount || fast.Generation != full.Generation || len(fast.Members) > 2 {
					t.Errorf("%s on %q: fast read count %d generation %d members %d, full %d %d", actor, target, fast.MemberCount, fast.Generation, len(fast.Members), full.MemberCount, full.Generation)
				}
				for _, expected := range []uint64{full.Generation, full.Generation + 1} {
					if a, b := decide(fast, actor, target, expected), decide(full, actor, target, expected); !reflect.DeepEqual(a, b) {
						t.Errorf("%s on %q (generation %d): fast %+v, full %+v", actor, target, expected, a, b)
					}
				}
				if a, b := replayAuthority(fast, fast, actor, "role", MutationRequest{AccountID: target}), replayAuthority(full, full, actor, "role", MutationRequest{AccountID: target}); a != b {
					t.Errorf("%s on %q: replay authority fast %v, full %v", actor, target, a, b)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A team write knows, of the members its policy does not name, one per role and how many there are (policyInventoryForTx).
// It must decide, store, show and count what the whole member list gives.
func TestPostgresPolicyInventoryForAFewAccountsDecidesLikeTheWholeTeam(t *testing.T) {
	f := newPolicyFixture(t)
	prefix := f.team + "_few"
	f.addMembers(prefix, 30)
	f.exec(`UPDATE paperboat.team_members SET role=CASE (hashtext(account_id)%3+3)%3 WHEN 0 THEN 'billing' WHEN 1 THEN 'auditor' ELSE 'member' END WHERE team_id=$1 AND account_id LIKE $2||'%'`, f.team, prefix)
	u := func(account string) string { return `"user:` + f.email(account) + `"` }
	var few []string
	rows, err := f.store.SQL().QueryContext(f.ctx, `SELECT account_id FROM paperboat.team_members WHERE team_id=$1 AND account_id LIKE $2||'%' ORDER BY 1 LIMIT 3`, f.team, prefix)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		few = append(few, id)
	}
	rows.Close()
	policies := []string{
		`{"rules": []}`,
		`{"allow_private_access": true, "rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["*"]}]}`,
		fmt.Sprintf(`{"rules": [{"src": ["role:member"], "dst": ["machine:db1"], "allow": ["terminal", "exec"]}, {"src": [%s], "dst": ["machine:db1"], "deny": ["exec"]},
		  {"src": ["role:admin"], "dst": ["env:team"], "allow": ["env_read", "env_write"]}, {"src": [%s], "dst": ["env:team"], "allow": ["env_read"]}]}`, u(few[0]), u(few[1])),
		fmt.Sprintf(`{"groups": {"group:ops": [%s, %s]}, "tags": {"tag:prod": ["machine:runner"]}, "rules": [{"src": ["group:ops"], "dst": ["tag:prod"], "allow": ["files"]},
		  {"src": ["role:auditor"], "dst": ["machine:db1"], "allow": ["terminal"]}, {"src": ["role:owner", "role:billing"], "dst": ["machine:*"], "allow": ["exit_node"]},
		  {"src": ["*"], "dst": ["machine:%s/web1"], "allow": ["inspect"]}]}`, u(few[0]), u(few[2]), f.email(f.member)),
	}
	viewers := append([]string{f.owner, f.admin, f.member, f.other}, few...)
	for i, source := range policies {
		f.save(source)
		for j, next := range policies {
			if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
				w := Workspace{TeamID: f.team}
				cur, err := policyTx(ctx, tx, w)
				if err != nil {
					return err
				}
				whole, err := policyInventoryTx(ctx, tx, w)
				if err != nil {
					return err
				}
				// The file being written names few[0..2]: the caller passes whom its edit adds.
				some, others, err := policyInventoryForTx(ctx, tx, w, cur.source, few)
				if err != nil {
					return err
				}
				if len(some.Members) >= len(whole.Members) || len(others) == 0 {
					t.Fatalf("policy %d: %d of %d members loaded, %v", i, len(some.Members), len(whole.Members), others)
				}
				if got, want := string(external(cur.source, some)), string(external(cur.source, whole)); got != want {
					t.Errorf("policy %d reads %s, with everybody %s", i, got, want)
				}
				type result struct {
					stored       policy.Stored
					source       string
					gained, lost int
				}
				decide := func(inv policy.Inventory, others map[string]int) (r result) {
					_, c, errs := policy.Validate([]byte(next), inv, policy.Limits{})
					if len(errs) > 0 {
						t.Fatal(errs)
					}
					internal, err := policy.Internalize([]byte(next), inv)
					if err != nil {
						t.Fatal(err)
					}
					r.stored, r.source = c.Store(), string(internal)
					r.gained, r.lost = changeCounts(policy.Changes(compileStored(cur.source, inv), c), others)
					return r
				}
				if got, want := decide(some, others), decide(whole, nil); !reflect.DeepEqual(got, want) {
					t.Errorf("policy %d to %d:\n got %+v\nwant %+v", i, j, got, want)
				}
				for _, viewer := range viewers {
					a, err := teamPolicyTx(ctx, tx, f.team, []string{viewer})
					if err != nil {
						return err
					}
					b, err := teamPolicyTx(ctx, tx, f.team, nil)
					if err != nil {
						return err
					}
					if got, want := a.compiled().SeenBy(viewer).MachineIDs(), b.compiled().SeenBy(viewer).MachineIDs(); !reflect.DeepEqual(got, want) {
						t.Errorf("policy %d: %s sees machines %v, with everybody %v", i, viewer, got, want)
					}
					if !reflect.DeepEqual(machineGrants(a), machineGrants(b)) || !reflect.DeepEqual(policyGrants(a, f.team), policyGrants(b, f.team)) {
						t.Errorf("policy %d: the grants shown to %s differ", i, viewer)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
}
