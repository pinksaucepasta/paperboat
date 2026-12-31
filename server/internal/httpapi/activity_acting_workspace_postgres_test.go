package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func TestActivityActingWorkspace(t *testing.T) {
	f := newActivityFixture(t)
	ctx := t.Context()
	teamA, teamB, teamC := f.team+"-a", f.team+"-b", f.team+"-c"
	teamMachine := f.machine + "_team"
	f.exec(`INSERT INTO teams(team_id,owner_account,display_name,generation) VALUES($1,$4,'A',1),($2,$4,'B',1),($3,$4,'C',1)`, teamA, teamB, teamC, f.owner)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$4,1,'admin',true),($2,$4,1,'admin',true),($3,$4,1,'admin',true),($1,$5,1,'member',true)`, teamA, teamB, teamC, f.owner, f.other)
	f.exec(`INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$3,$4,true),($2,'machine',$3,$4,true)`, teamA, teamB, f.machine, f.owner)
	f.exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id) VALUES($1,$2,$1,'team-machine','linux','amd64','/workspace','online','occupied',true,1,$3)`, teamMachine, f.owner, teamA)

	ws := workspace.New(f.store, "")
	invoke := func(actor, selector string, actorType audit.ActorType, machineID, eventType string, meta map[string]any) (int, string, bool) {
		t.Helper()
		var eventID string
		handler := workspaceQueryContext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: actor}}))
			requireWorkspaceSelection(ws, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ev := audit.Event{ActorUserID: actor, ActorType: actorType, EventType: eventType, ResourceType: "user_machine", ResourceID: machineID, Metadata: meta}
				eventID = "ev_acting_" + machineID + "_" + selector + "_" + eventType + "_" + string(actorType)
				ev.ID = eventID
				if err := f.writer.Write(r.Context(), ev); err != nil {
					t.Fatal(err)
				}
				w.WriteHeader(http.StatusOK)
			})).ServeHTTP(w, r)
		}))
		target := "/v1/machines/" + machineID
		if selector != "" {
			target += "?workspace=" + selector
		}
		req := httptest.NewRequest(http.MethodPatch, target, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			return rec.Code, "", false
		}
		var got string
		var leaked bool
		if err := f.store.SQL().QueryRowContext(ctx, `SELECT activity_workspace_id, metadata ? 'acting_workspace' FROM audit_events WHERE id=$1`, eventID).Scan(&got, &leaked); err != nil {
			t.Fatal(err)
		}
		return rec.Code, got, leaked
	}

	// Owner acting on a shared Personal machine with teamA selected logs in teamA only.
	if code, got, leaked := invoke(f.owner, teamA, audit.ActorUser, f.machine, "machine.renamed", nil); code != 200 || got != "team:"+teamA || leaked {
		t.Fatalf("teamA selected: code=%d ws=%q leaked=%t, want 200 team:%s false", code, got, leaked, teamA)
	}
	// Owner acting in Personal logs in Personal only.
	if code, got, leaked := invoke(f.owner, "personal", audit.ActorUser, f.machine, "machine.type_changed", nil); code != 200 || got != "personal:"+f.owner || leaked {
		t.Fatalf("personal selected: code=%d ws=%q leaked=%t, want 200 personal:%s false", code, got, leaked, f.owner)
	}
	// Spoofed acting_workspace in metadata is ignored (stripped by audit.write).
	if code, got, leaked := invoke(f.owner, "", audit.ActorUser, f.machine, "machine.sleep_settings_changed", map[string]any{"acting_workspace": "team:" + teamB}); code != 200 || got != "personal:"+f.owner || leaked {
		t.Fatalf("spoofed metadata: code=%d ws=%q leaked=%t, want 200 personal:%s false", code, got, leaked, f.owner)
	}
	// Team-selected system event (machine acting on its own) stays in the machine's home workspace.
	if code, got, leaked := invoke(f.owner, teamA, audit.ActorSystem, f.machine, "machine.installation_failed", nil); code != 200 || got != "personal:"+f.owner || leaked {
		t.Fatalf("system event under teamA: code=%d ws=%q leaked=%t, want 200 personal:%s false", code, got, leaked, f.owner)
	}
	// Team-owned machine cannot be filed under personal.
	if code, got, leaked := invoke(f.owner, "personal", audit.ActorUser, teamMachine, "machine.renamed", nil); code != 200 || got != "team:"+teamA || leaked {
		t.Fatalf("team-owned machine under personal: code=%d ws=%q leaked=%t, want 200 team:%s false", code, got, leaked, teamA)
	}
	// Direct SQL insert naming a team that does not hold the machine, or where the actor is not a member, falls back to home workspace.
	for name, tc := range map[string]struct{ actor, team string }{
		"unshared team": {f.owner, teamC},
		"non-member":    {f.other, teamB},
	} {
		var got string
		var leaked bool
		err := f.store.SQL().QueryRowContext(ctx, `INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,metadata)
VALUES($1,$2,'user','machine.renamed','user_machine',$3,jsonb_build_object('acting_workspace','team:'||$4::text))
RETURNING activity_workspace_id, metadata ? 'acting_workspace'`, "ev_sql_"+tc.team+"_"+tc.actor, tc.actor, f.machine, tc.team).Scan(&got, &leaked)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != "personal:"+f.owner || leaked {
			t.Fatalf("%s: ws=%q leaked=%t, want personal:%s false", name, got, leaked, f.owner)
		}
	}
}
