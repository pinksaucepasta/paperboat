package teambucket

import (
	"context"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/shared/recording"
)

func garagePlace(t *testing.T) ownstorage.Place {
	t.Helper()
	address := os.Getenv("PAPERBOAT_TEST_GARAGE_ADDRESS")
	if address == "" {
		t.Skip("tools/ci/job.sh sets PAPERBOAT_TEST_GARAGE_ADDRESS")
	}
	return ownstorage.Place{Endpoint: "http://" + address, Region: "garage", Bucket: os.Getenv("PAPERBOAT_TEST_GARAGE_BUCKET"), PathStyle: true,
		AccessKey: os.Getenv("PAPERBOAT_TEST_GARAGE_ACCESS_KEY"), SecretKey: os.Getenv("PAPERBOAT_TEST_GARAGE_SECRET_KEY")}
}

// What a removed account, team or recording left on the server's storage is listed and deleted, and nothing else.
func TestGarageClearsRemovedWorkspaces(t *testing.T) {
	place := garagePlace(t)
	client := &http.Client{Timeout: 30 * time.Second}
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Fatal("Garage is here but PostgreSQL is not")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	if err := db.Migrate(context.Background(), database); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM paperboat.storage_cleanup`)
	alice, bob, team := "ga_"+uuid.NewString(), "gb_"+uuid.NewString(), "gc-"+strings.ReplaceAll(uuid.NewString(), "-", "")[:20]
	for _, u := range []string{alice, bob} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, u)
	}
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, bob)

	store, err := OpenServer(ctx, place, client, "")
	if err != nil {
		t.Fatal(err)
	}
	put := func(key string) {
		t.Helper()
		if _, err := store.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(place.Bucket), Key: &key, Body: strings.NewReader("x"), ContentLength: aws.Int64(1)}); err != nil {
			t.Fatal(err)
		}
	}
	list := func(prefix string) int {
		t.Helper()
		page, err := store.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(place.Bucket), Prefix: &prefix})
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Contents)
	}
	folder := func(scope string) string { return workspacePrefix(scope) + "/" }
	for _, scope := range []string{recording.PersonalScope(alice), team, recording.PersonalScope(bob)} {
		var fromSQL string
		if err := database.SQL().QueryRowContext(ctx, `SELECT paperboat.workspace_folder($1)`, scope).Scan(&fromSQL); err != nil || fromSQL != folder(scope) {
			t.Fatalf("the database names the folder of %s %q (%v), the server %q", scope, fromSQL, err, folder(scope))
		}
	}
	gone := []string{folder(recording.PersonalScope(alice)), folder(team), folder(recording.PersonalScope(bob)) + "v1/recordings/rec_gone/"}
	kept := folder(recording.PersonalScope(bob)) + "v1/recordings/rec_kept/"
	for _, prefix := range append(slices.Clone(gone), kept) {
		for _, name := range []string{"a", "b", "c"} {
			put(prefix + name)
		}
	}

	// A listing shorter than the folder leaves the rest for the next pass.
	empty, deleted, err := store.clear(ctx, gone[0], 2)
	if err != nil || empty || deleted != 2 || list(gone[0]) != 1 {
		t.Fatalf("first part = %v %d %v, %d left", empty, deleted, err, list(gone[0]))
	}

	exec(`UPDATE paperboat.users SET status='deleted' WHERE id=$1`, alice)
	exec(`UPDATE paperboat.teams SET deleted_at=now() WHERE team_id=$1`, team)
	exec(`SELECT paperboat.queue_storage_cleanup($1)`, gone[2])
	service := New(database, "test-bucket-custody-key")
	service.WithoutPlans(&ownstorage.Storage{DB: database, Here: &place, Timeout: 30 * time.Second})
	// Upload links signed before the removal may still be used: nothing is cleared yet.
	if err := service.ClearRemoved(ctx); err != nil || list(gone[1]) != 3 {
		t.Fatalf("cleared too early: %v, %d left", err, list(gone[1]))
	}
	service.now = func() time.Time { return time.Now().Add(time.Hour) }
	if err := service.ClearRemoved(ctx); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range gone {
		if n := list(prefix); n != 0 {
			t.Errorf("%s still holds %d objects", prefix, n)
		}
	}
	if n := list(kept); n != 3 {
		t.Errorf("another recording of the account lost objects: %d left", n)
	}
	var notes int
	if err := database.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.storage_cleanup`).Scan(&notes); err != nil || notes != 0 {
		t.Errorf("%d notes left, %v", notes, err)
	}
	if _, err := database.SQL().ExecContext(ctx, `SELECT paperboat.queue_storage_cleanup('diagnostics/')`); err == nil {
		t.Error("the database took a folder outside the workspaces")
	}
	if _, _, err := store.clear(ctx, kept, 10); err != nil {
		t.Fatal(err)
	}
}

// The operator's own rules in the bucket survive; only the rule named "paperboat" is written, once.
func TestGarageKeepsForeignCORSRules(t *testing.T) {
	place := garagePlace(t)
	client := &http.Client{Timeout: 30 * time.Second}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	store, err := OpenServer(ctx, place, client, "")
	if err != nil {
		t.Fatal(err)
	}
	bucket := aws.String(place.Bucket)
	if _, err := store.client.PutBucketCors(ctx, &s3.PutBucketCorsInput{Bucket: bucket, CORSConfiguration: &types.CORSConfiguration{CORSRules: []types.CORSRule{
		{ID: aws.String("theirs"), AllowedOrigins: []string{"https://their-app.example.test"}, AllowedMethods: []string{http.MethodGet}},
	}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.client.DeleteBucketCors(context.Background(), &s3.DeleteBucketCorsInput{Bucket: bucket})
	})
	rules := func() map[string][]string {
		t.Helper()
		out, err := store.client.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: bucket})
		if err != nil {
			t.Fatal(err)
		}
		found := map[string][]string{}
		for _, r := range out.CORSRules {
			id := aws.ToString(r.ID)
			if _, twice := found[id]; twice {
				t.Fatalf("rule %q twice", id)
			}
			found[id] = r.AllowedOrigins
		}
		return found
	}
	for _, origin := range []string{"https://console.example.test", "https://console.example.test", "https://moved.example.test"} {
		if err := store.AllowBrowsers(ctx, []string{origin}); err != nil {
			t.Fatal(err)
		}
		got := rules()
		if len(got) != 2 || !slices.Equal(got["theirs"], []string{"https://their-app.example.test"}) || !slices.Equal(got["paperboat"], []string{origin}) {
			t.Fatalf("rules after allowing %s = %v", origin, got)
		}
		// What Garage answers reads as already right, so the next start writes nothing.
		present, err := store.client.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: bucket})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range present.CORSRules {
			if aws.ToString(r.ID) == corsRule && !sameRule(r, paperboatRule([]string{origin})) {
				t.Fatalf("the written rule reads back as another: %+v", r)
			}
		}
	}
	// Rules that cannot be read are not overwritten.
	place.SecretKey = strings.Repeat("0", 64)
	stranger, err := OpenServer(ctx, place, client, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := stranger.AllowBrowsers(ctx, []string{"https://console.example.test"}); err == nil || !strings.Contains(err.Error(), "read the bucket's CORS rules") {
		t.Fatalf("with rules that cannot be read = %v", err)
	}
}
