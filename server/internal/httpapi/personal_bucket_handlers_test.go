package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
)

// A server with plans has no personal bucket routes, so they answer like any endpoint it lacks.
func TestPersonalBucketRoutesOnlyWithoutPlans(t *testing.T) {
	pass := func(h http.Handler) http.Handler { return h }
	for _, without := range []bool{false, true} {
		service := teambucket.New(nil, "")
		if without {
			service.WithoutPlans(nil)
		}
		mux := http.NewServeMux()
		registerTeamBucketRoutes(mux, service, pass, pass)
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			if _, pattern := mux.Handler(httptest.NewRequest(method, "/v1/me/bucket", nil)); (pattern != "") != without {
				t.Fatalf("without plans %v: %s /v1/me/bucket has pattern %q", without, method, pattern)
			}
		}
	}
}

// Having no bucket is not an error: both bucket reads answer 200 {"data":null}.
func TestBucketReadsReturnNullWhenUnconfigured(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	x := fmt.Sprint(time.Now().UnixNano())
	owner, team := "usr_bkt_"+x, "team_bkt_"+x
	t.Cleanup(func() {
		for _, q := range [][2]string{
			{"billing_workspaces WHERE team_id", team},
			{"teams WHERE team_id", team},
			{"users WHERE id", owner},
		} {
			_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.`+q[0]+`=$1`, q[1])
		}
	})
	if _, err := store.SQL().ExecContext(t.Context(), `INSERT INTO paperboat.users(id,workos_subject,primary_email,display_name,status) VALUES($1,$1,$1||'@example.test','Owner','active')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(t.Context(), `INSERT INTO paperboat.teams(team_id,owner_account,display_name,generation) VALUES($1,$2,'Bucket Team',1)`, team, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(t.Context(), `INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(t.Context(), `INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('bw-'||$1,$1,'active','team-pro',4,now()-interval '1 hour',now()+interval '1 hour')`, team); err != nil {
		t.Fatal(err)
	}
	service := teambucket.New(store, "test-bucket-custody-key")
	service.WithoutPlans(nil)
	asUser := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: owner, Status: "active"}})
			h.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	mux := http.NewServeMux()
	registerTeamBucketRoutes(mux, service, asUser, asUser)
	for _, path := range []string{"/v1/me/bucket", "/v1/teams/" + team + "/bucket"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"data":null}` {
			t.Errorf("GET %s = %d %q, want 200 {\"data\":null}", path, rec.Code, rec.Body.String())
		}
	}
}
