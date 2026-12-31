package machineevents

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"
)

// A team's topic is one notification and one row for all its members (migration 817): it answers the waits of a member's
// machine, app and console, also of one who joined while they waited, and not those of an outsider. Who leaves is told
// once, sees no generation go down, and hears nothing of the team afterwards.
func TestTeamTopicAnswersTheWaitsOfItsMembersOnPostgres(t *testing.T) {
	f := newAccountWaitFixture(t)
	ctx, hub, exec := f.ctx, f.hub, f.exec
	team := "ttw-" + f.mine[len(f.mine)-12:]
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.other)
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machines WHERE id=$1`, team)
		_, _ = f.database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	publish := func() {
		t.Helper()
		exec(`SELECT paperboat.publish_team_topics(ARRAY[$1],ARRAY['inventory','machine_access'])`, team)
	}
	publish() // before anybody is a member

	type seen struct {
		machine, app map[string]int64
		console      string
	}
	read := func() seen {
		t.Helper()
		s := seen{machine: map[string]int64{TopicInventory: 0, TopicMachineAccess: 0}, app: map[string]int64{TopicInventory: 0, TopicMachineAccess: 0}}
		got, err := hub.Wait(ctx, f.mine+"_m", s.machine, 100*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		maps.Copy(s.machine, got)
		if got, err = hub.WaitAccount(ctx, f.mine, s.app, 100*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		maps.Copy(s.app, got)
		if s.console, err = hub.WaitInventory(ctx, f.mine, "session", "-", 100*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		return s
	}
	// answered runs the three waits from what they know, writes once they are held, and reports which were answered.
	answered := func(known seen, maxWait time.Duration, held []string, write func()) (machine, app, console bool) {
		t.Helper()
		results := make(chan func(), 3)
		go func() {
			got, err := hub.Wait(ctx, f.mine+"_m", known.machine, maxWait)
			results <- func() { machine = len(got) > 0; check(t, err) }
		}()
		go func() {
			got, err := hub.WaitAccount(ctx, f.mine, known.app, maxWait)
			results <- func() { app = len(got) > 0; check(t, err) }
		}()
		go func() {
			got, err := hub.WaitInventory(ctx, f.mine, "session", known.console, min(maxWait, MaxInventoryWait))
			results <- func() { console = got != known.console; check(t, err) }
		}()
		eventually(t, "the three waits to subscribe", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			for _, key := range held {
				if len(hub.subs[key]) != 3 {
					return false
				}
			}
			return true
		})
		write()
		started := time.Now()
		for range 3 {
			(<-results)()
		}
		if machine && app && console && time.Since(started) > 5*time.Second {
			t.Fatalf("answered after %v, want at once", time.Since(started))
		}
		return machine, app, console
	}
	account, teamKey := accountKey(f.mine), "team:"+team

	before := read()
	if m, a, c := answered(before, time.Second, []string{account}, publish); m || a || c {
		t.Fatalf("a team's topic answered an outsider: machine %v, app %v, console %v", m, a, c)
	}
	// Joining answers; from then on the team's topic does.
	if m, a, c := answered(before, 20*time.Second, []string{account}, func() {
		exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team, f.mine)
	}); !m || !a || !c {
		t.Fatalf("joining did not answer: machine %v, app %v, console %v", m, a, c)
	}
	member := read()
	if m, a, c := answered(member, 20*time.Second, []string{account, teamKey}, publish); !m || !a || !c {
		t.Fatalf("the team's topic did not answer a member: machine %v, app %v, console %v", m, a, c)
	}
	// The update state of a team's machine is one row for a team whose members all see it, and only the console hears it.
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','sha256:x')`, team)
	exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
SELECT id,0,false,'all','','all_machines','','terminal','[1,65536)'::int4range FROM paperboat.workspace_policies WHERE team_id=$1`, team)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,owner_team_id)
VALUES($1,$2,$1,'linux','amd64','/w','online','occupied',true,$1)`, team, f.other)
	eventually(t, "the hub to hear of the machine", func() bool { // a machine's generations come from memory until then
		member = read()
		return maps.Equal(member.machine, member.app)
	})
	if m, a, c := answered(member, time.Second, []string{account, teamKey}, func() {
		if err := PublishMachineUpdate(ctx, f.database.Pool(), team); err != nil {
			t.Fatal(err)
		}
	}); m || a || !c {
		t.Fatalf("an update step answered: machine %v, app %v, console %v, want the console alone", m, a, c)
	}
	var teamRows, accountRows int
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.team_topic_bumps WHERE team_id=$1 AND topic=$2),
(SELECT count(*) FROM paperboat.account_topic_bumps WHERE account_id IN ($3,$4) AND topic=$2)`, team, TopicMachineUpdates, f.mine, f.other).Scan(&teamRows, &accountRows); err != nil || teamRows != 1 || accountRows != 0 {
		t.Fatalf("an update step wrote %d team and %d account rows (%v), want 1 and 0", teamRows, accountRows, err)
	}
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, f.mine)
	var left seen
	eventually(t, "the hub to hear of the leave", func() bool {
		left = read()
		return maps.Equal(left.machine, left.app)
	})
	for topic, generation := range member.machine {
		if left.machine[topic] <= generation || left.app[topic] <= member.app[topic] {
			t.Fatalf("leaving moved %s from %d to %d (app %d to %d), want up", topic, generation, left.machine[topic], member.app[topic], left.app[topic])
		}
	}
	exec(`SELECT paperboat.fold_account_topic_bumps(100000)`)
	if folded := read(); !maps.Equal(folded.machine, left.machine) || !maps.Equal(folded.app, left.app) || folded.console != left.console {
		t.Fatalf("folding changed the generations: %+v, before %+v", folded, left)
	}
	if m, a, c := answered(left, time.Second, []string{account}, publish); m || a || c {
		t.Fatalf("a team's topic answered a member who left: machine %v, app %v, console %v", m, a, c)
	}
	if again := read(); !maps.Equal(again.machine, left.machine) || again.console != left.console {
		t.Fatalf("a team's topic moved the generations of a member who left: %+v, before %+v", again, left)
	}
	// A change of the installation's private domain is one row for everybody, and reaches who is in no team.
	domain := "wsd_" + strings.TrimPrefix(team, "ttw-")
	exec(`INSERT INTO paperboat.workspace_domains(id,hostname,purpose,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,replace($1,'_','-')||'.example.test','private','installation','pending',$2)`, domain, f.other)
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.workspace_domains WHERE id=$1`, domain)
	})
	rows := func() (everybody, accounts int) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.team_topic_bumps WHERE team_id=''),(SELECT count(*) FROM paperboat.account_topic_bumps)`).Scan(&everybody, &accounts); err != nil {
			t.Fatal(err)
		}
		return everybody, accounts
	}
	everybody, accounts := rows()
	if m, a, c := answered(left, time.Second, []string{account, "team:"}, func() {
		exec(`UPDATE paperboat.workspace_domains SET is_default=true WHERE id=$1`, domain)
	}); !m || !a || c {
		t.Fatalf("a change of the installation's domain answered: machine %v, app %v, console %v, want the first two", m, a, c)
	}
	if e, a := rows(); e != everybody+1 || a != accounts {
		t.Fatalf("it wrote %d rows for everybody and %d for accounts, want 1 and 0", e-everybody, a-accounts)
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Error(err)
	}
}
