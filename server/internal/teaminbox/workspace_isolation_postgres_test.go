package teaminbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	serverconfig "github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

func TestInventoryFiltersBySelectedWorkspace(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(serverconfig.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	service, err := New(store, serverconfig.FileTransferPolicy{MaxBatchFiles: 10})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, sender := "tiws_owner_"+suffix, "tiws_sender_"+suffix
	ownMachine, otherMachine := "tiws_own_"+suffix, "tiws_src_"+suffix
	teamA, teamB := "tiws-a-"+suffix, "tiws-b-"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`DELETE FROM paperboat.team_inbox_requests WHERE recipient_account=$1 OR sender_account=$2`, []any{owner, sender}},
			{`DELETE FROM paperboat.team_resource_bindings WHERE team_id IN ($1,$2)`, []any{teamA, teamB}},
			{`DELETE FROM paperboat.team_members WHERE team_id IN ($1,$2)`, []any{teamA, teamB}},
			{`DELETE FROM paperboat.billing_workspaces WHERE team_id IN ($1,$2)`, []any{teamA, teamB}},
			{`DELETE FROM paperboat.teams WHERE team_id IN ($1,$2)`, []any{teamA, teamB}},
			{`DELETE FROM paperboat.user_machines WHERE user_id IN ($1,$2)`, []any{owner, sender}},
			{`DELETE FROM paperboat.users WHERE id IN ($1,$2)`, []any{owner, sender}},
		} {
			_, _ = store.SQL().ExecContext(c, q.sql, q.args...)
		}
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active'),($2,$2,$2||'@example.test','active')`, owner, sender)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
VALUES($1,$3,$1,'own','linux','amd64','/w','online','occupied',true,ARRAY['file_receive'],ARRAY['file_receive']),
      ($2,$4,$2,'src','linux','amd64','/w','online','occupied',true,ARRAY['file_receive'],ARRAY['file_receive'])`, ownMachine, otherMachine, owner, sender)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,display_name,generation) VALUES($1,$3,'A',1),($2,$3,'B',1)`, teamA, teamB, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$3,1,'admin',true),($1,$4,1,'member',true),($2,$3,1,'admin',true),($2,$4,1,'member',true)`, teamA, teamB, owner, sender)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$3,$4,true),($2,'machine',$3,$4,true)`, teamA, teamB, ownMachine, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour'),('team:'||$2,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, teamA, teamB)

	reqPersonal, reqA, reqB := "req_p_"+suffix, "req_a_"+suffix, "req_b_"+suffix
	exec(`INSERT INTO paperboat.team_inbox_requests(request_id,operation_id,team_id,sender_account,recipient_account,source_machine_id,destination_machine_id,batch_id,manifest_digest,sealed_manifest,file_count,total_bytes,status,decision_kind,policy_generation,expires_at)
VALUES($1,$1,$4,$5,$5,$6,$7,$1,repeat('a',64),decode(repeat('ab',64),'hex'),1,1,'approved','automatic',1,now()+interval '1 hour'),
      ($2,$2,$8,$10,$5,$6,$7,$2,repeat('b',64),decode(repeat('ab',64),'hex'),1,1,'pending','manual',1,now()+interval '1 hour'),
      ($3,$3,$9,$10,$5,$6,$7,$3,repeat('c',64),decode(repeat('ab',64),'hex'),1,1,'pending','manual',1,now()+interval '1 hour')`,
		reqPersonal, reqA, reqB, recording.PersonalScope(owner), owner, otherMachine, ownMachine, teamA, teamB, sender)

	idsOf := func(ctx context.Context) []string {
		t.Helper()
		page, total, err := service.Inventory(ctx, owner, "", "", "", 50, 0)
		if err != nil {
			t.Fatal(err)
		}
		if total != len(page.Requests) {
			t.Fatalf("total=%d len=%d", total, len(page.Requests))
		}
		out := make([]string, len(page.Requests))
		for i, r := range page.Requests {
			out[i] = r.RequestID
		}
		slices.Sort(out)
		return out
	}
	for name, tc := range map[string]struct {
		ctx  context.Context
		want []string
	}{
		"personal": {workspace.WithContext(ctx, workspace.Scope{ID: "personal"}), []string{reqPersonal}},
		"teamA":    {workspace.WithContext(ctx, workspace.Scope{ID: teamA, TeamID: teamA}), []string{reqA}},
		"teamB":    {workspace.WithContext(ctx, workspace.Scope{ID: teamB, TeamID: teamB}), []string{reqB}},
		"unscoped": {ctx, []string{reqA, reqB, reqPersonal}},
	} {
		if got := idsOf(tc.ctx); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
	// Opening a request from a notification works even while another workspace is selected.
	if got, err := service.Get(workspace.WithContext(ctx, workspace.Scope{ID: teamA, TeamID: teamA}), owner, reqB); err != nil || got.RequestID != reqB {
		t.Fatalf("Get reqB while in teamA: %+v %v", got, err)
	}
	// The team's log names the team's machine, never the member's own computer the file came from.
	rollback := errors.New("rollback")
	err = store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := auditLifecycleTx(ctx, tx, owner, Request{RequestID: reqA, TeamID: teamA, SenderAccount: sender, RecipientAccount: owner,
			SourceMachineID: otherMachine, DestinationMachineID: ownMachine}, "completed", reqA, "completed"); err != nil {
			return err
		}
		var event string
		if err := tx.QueryRow(ctx, `SELECT coalesce(targets::text,'')||metadata::text FROM paperboat.audit_events WHERE event_type='file.completed' AND resource_id=$1`, teamA).Scan(&event); err != nil {
			return err
		}
		if !strings.Contains(event, ownMachine) || strings.Contains(event, otherMachine) {
			t.Errorf("event names the wrong machines: %s", event)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
}
