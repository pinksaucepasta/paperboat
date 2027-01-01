package teambucket

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/ownstorage"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	shared "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// Without plans every workspace has a folder of the server's storage and may connect its own bucket, which then wins; a
// person reaches only their own. With plans a personal workspace has nothing.
func TestPostgresServerStorageAndPersonalBuckets(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	t.Cleanup(cancel)
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	alice, bob := "pa_"+uuid.NewString(), "pb_"+uuid.NewString()
	team := "srv-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:20]
	for _, u := range []string{alice, bob} {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, u); err != nil {
			t.Fatal(err)
		}
	}
	bucket := httptest.NewTLSServer(&fakeS3{objects: map[string][]byte{}})
	t.Cleanup(bucket.Close)
	transport := bucket.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com" // the test certificate's name
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, bucket.Listener.Addr().String())
	}
	own := &ownstorage.Storage{DB: store, Here: &ownstorage.Place{Endpoint: "https://files.example.test/", Region: "test-region", Bucket: "server-bucket", PathStyle: true,
		AccessKey: "server-access", SecretKey: "server-secret"}}

	planned := New(store, "test-bucket-custody-key")
	without := New(store, "test-bucket-custody-key")
	without.WithoutPlans(own)
	without.client = func() *http.Client { return &http.Client{Transport: transport} }
	storeOf := func(s *Service, scope string) (shared.Config, error) {
		var out shared.Config
		err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			found, err := s.StoreFor(ctx, tx, scope)
			if err == nil {
				out = found.Config()
			}
			return err
		})
		return out, err
	}

	if _, err := storeOf(planned, team); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a team without a bucket on a server with plans = %v", err)
	}
	if _, err := storeOf(planned, recording.PersonalScope(alice)); !errors.Is(err, ErrPersonal) {
		t.Fatalf("a personal workspace on a server with plans = %v", err)
	}

	seen := map[string]bool{}
	folder := regexp.MustCompile(`^workspaces/[0-9a-f]{64}$`)
	for _, scope := range []string{team, team + "0", recording.PersonalScope(alice), recording.PersonalScope(bob)} {
		c, err := storeOf(without, scope)
		if err != nil || c.Bucket != "server-bucket" || c.Endpoint != "https://files.example.test" || !folder.MatchString(c.Prefix) || seen[c.Prefix] {
			t.Fatalf("default storage of %s = %+v, %v", scope, c, err)
		}
		seen[c.Prefix] = true
		var fromSQL string
		if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.workspace_folder($1)`, scope).Scan(&fromSQL); err != nil || fromSQL != c.Prefix+"/" {
			t.Fatalf("the database names the folder of %s %q (%v), the server %q", scope, fromSQL, err, c.Prefix)
		}
		in := shared.Input{Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, Prefix: c.Prefix, AccessKeyID: "AKIAEXAMPLE"}
		if err := in.Validate(); err != nil {
			t.Fatalf("the folder is not a valid prefix: %v", err)
		}
	}

	input := shared.Input{Endpoint: "https://bucket.example.test", Region: "us-east-1", Bucket: "alice-bucket", Prefix: "mine", PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "secret"}
	// An account that a company's sign-in made gets none before its person signed in to it themselves.
	madeBy := func(team any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.users SET made_by_company=$2 WHERE id=$1`, alice, team); err != nil {
			t.Fatal(err)
		}
	}
	madeBy("team")
	var first *emailpolicy.ConfirmFirstError
	if _, err := without.PutPersonal(ctx, alice, input); !errors.As(err, &first) {
		t.Fatalf("storage of an account nobody signed in to yet: %v", err)
	}
	madeBy(nil)
	if _, err := without.PutPersonal(ctx, alice, input); err != nil {
		t.Fatal(err)
	}
	if c, err := storeOf(without, recording.PersonalScope(alice)); err != nil || c.Bucket != "alice-bucket" || c.Prefix != "mine" {
		t.Fatalf("own bucket does not win: %+v, %v", c, err)
	}
	if c, err := storeOf(without, recording.PersonalScope(bob)); err != nil || c.Bucket != "server-bucket" {
		t.Fatalf("another account got %+v, %v", c, err)
	}
	if _, err := without.GetPersonal(ctx, bob); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account's read = %v", err)
	}
	if err := without.DeletePersonal(ctx, bob); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account's removal = %v", err)
	}
	// The team routes never reach a person's bucket, whatever the path names.
	if _, err := without.Get(ctx, bob, recording.PersonalScope(alice)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a team route read a personal bucket: %v", err)
	}
	if got, err := without.GetPersonal(ctx, alice); err != nil || got.Bucket != "alice-bucket" {
		t.Fatalf("own read = %+v, %v", got, err)
	}
	if err := without.DeletePersonal(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if c, err := storeOf(without, recording.PersonalScope(alice)); err != nil || c.Bucket != "server-bucket" {
		t.Fatalf("after removal = %+v, %v", c, err)
	}
}
