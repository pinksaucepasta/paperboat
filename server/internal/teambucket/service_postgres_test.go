package teambucket

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// Machines stop asking for uploads while their team has no bucket: saving one moves their recording_policy topic.
func TestPostgresSavingABucketTellsTheTeamsMachines(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	x := strings.ReplaceAll(time.Now().UTC().Format("150405.000000000"), ".", "")
	team, owner, machine := "bucket-"+x, "bo_"+x, "mb_"+x
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, q := range [][2]string{{"recording_keys WHERE team_id", team}, {"user_machines WHERE id", machine}, {"teams WHERE team_id", team}, {"users WHERE id", owner}} {
			_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.`+q[0]+`=$1`, q[1])
		}
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('bw-'||$1,$1,'active','team-pro',4,now()-interval '1 hour',now()+interval '1 hour')`, team)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,owner_team_id) VALUES($1,$2,$1,'prod','linux','amd64','/w','online','occupied',true,$3)`, machine, owner, team)
	exec(`INSERT INTO paperboat.recording_keys(team_id,generation,public_key,signing_public_key,created_by) VALUES($1,1,decode(repeat('01',1216),'hex'),decode(repeat('02',32),'hex'),$2)`, team, owner)
	topic := func() (generation int64) {
		_ = store.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='recording_policy'),0)`, machine).Scan(&generation)
		return generation
	}

	bucket := httptest.NewTLSServer(&fakeS3{objects: map[string][]byte{}})
	t.Cleanup(bucket.Close)
	s := New(store, "test-bucket-custody-key")
	transport := bucket.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com" // the test certificate's name
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, bucket.Listener.Addr().String())
	}
	s.client = func() *http.Client { return &http.Client{Transport: transport} }
	before := topic()
	if _, err := s.Put(ctx, owner, team, shared.Input{Endpoint: "https://bucket.example.test", Region: "us-east-1", Bucket: "team-bucket", Prefix: "paperboat", PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "secret"}); err != nil {
		t.Fatal(err)
	}
	if topic() <= before {
		t.Fatal("saving a bucket did not move the machine's recording_policy topic")
	}
}
