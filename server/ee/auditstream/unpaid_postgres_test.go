package auditstream

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// The stream went on after a team was unpaid, suspended or deleted. It stops without counting as a failure, never keeps
// other teams' destinations waiting, and sends what was missed once the team is paid or active again.
func TestPostgresAuditStreamStopsForAnUnpaidTeamAndCatchesUp(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	owner, team := "asu_owner_"+x, "asu-"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,$1||'@example.test','active',true)`, owner)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Unpaid stream team')`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active',2,now()-interval '60 days',now()+interval '30 days')`, team)
	var got string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got += string(body)
	}))
	defer srv.Close()
	s := New(store, activity.New(store, config.Default().Business), config.Default().Business, "test-encryption-key-0123456789abcdef", config.TransactionalMail{From: "a@example.test", ConsoleOrigin: "https://console.example.test"}, false)
	s.client = func() httpDoer { return srv.Client() }
	if _, err := s.Configure(ctx, owner, team, "https", Input{URL: "https://siem.example.test/hook"}); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.audit_stream_destinations SET url=$2 WHERE team_id=$1`, team, srv.URL)
	event := 0
	// tick writes one audit event, runs the worker and returns whether that event and all missed before it were sent.
	var missed []string
	tick := func(when string, sent bool) {
		t.Helper()
		event++
		id := fmt.Sprintf("event_asu_%d_%s", event, x)
		if err := audit.NewWriter(store).Write(ctx, audit.Event{ID: id, ActorUserID: owner, ActorType: audit.ActorUser, EventType: "flow_log.exported", ResourceType: "team", ResourceID: team}); err != nil {
			t.Fatal(err)
		}
		exec(`ALTER TABLE paperboat.audit_events DISABLE TRIGGER audit_events_append_only`)
		exec(`UPDATE paperboat.audit_events SET created_at=now()-interval '1 minute' WHERE resource_id=$1`, team)
		exec(`ALTER TABLE paperboat.audit_events ENABLE TRIGGER audit_events_append_only`)
		exec(`UPDATE paperboat.audit_stream_destinations SET next_attempt_at=now()-interval '1 second' WHERE team_id=$1`, team)
		got = ""
		if err := s.Deliver(ctx); err != nil {
			t.Fatal(err)
		}
		missed = append(missed, id)
		if !sent {
			var untouched bool
			if err := store.SQL().QueryRowContext(ctx, `SELECT attempts=0 AND failing_since IS NULL AND last_error IS NULL AND alerted_at IS NULL FROM paperboat.audit_stream_destinations WHERE team_id=$1`, team).Scan(&untouched); err != nil {
				t.Fatal(err)
			}
			if got != "" || !untouched {
				t.Errorf("%s: sent %q, not counted as failing=%v", when, got, untouched)
			}
			return
		}
		for _, id := range missed {
			if strings.Count(got, id) != 1 {
				t.Errorf("%s: event %s sent %d times in %q", when, id, strings.Count(got, id), got)
			}
		}
		missed = nil
	}
	tick("paid", true)
	exec(`UPDATE paperboat.billing_workspaces SET state='canceled',period_end=now()-interval '30 days' WHERE team_id=$1`, team)
	tick("unpaid", false)
	tick("still unpaid", false)
	exec(`UPDATE paperboat.billing_workspaces SET state='active',period_end=now()+interval '30 days' WHERE team_id=$1`, team)
	tick("paid again", true)
	exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, team, owner)
	tick("suspended", false)
	exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, team)
	tick("active again", true)

	// More unpaid destinations than one tick claims, all due longer: the paid one still gets its turn.
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) SELECT $1||'-u'||n,$2,1 FROM generate_series(1,25) n`, team, owner)
	exec(`INSERT INTO paperboat.audit_stream_destinations SELECT (jsonb_populate_record(d,jsonb_build_object('team_id',$1||'-u'||n,'next_attempt_at',now()-interval '1 day'))).*
 FROM paperboat.audit_stream_destinations d,generate_series(1,25) n WHERE d.team_id=$1`, team)
	tick("behind 25 unpaid ones", true)

	exec(`UPDATE paperboat.teams SET deleted_at=now() WHERE team_id=$1`, team)
	tick("deleted", false)
}
