package operator

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestReadExpectedErrorsRequireDirectNoRows(t *testing.T) {
	for _, noRows := range []error{pgx.ErrNoRows, sql.ErrNoRows} {
		if got := operatorReadAuthorizationError(noRows); got != ErrForbidden {
			t.Errorf("authorization no-row = %v, want forbidden", got)
		}
		if got := scanErr(noRows); got != ErrNotFound {
			t.Errorf("resource no-row = %v, want not found", got)
		}
	}

	joined := errors.Join(pgx.ErrNoRows, syscall.EIO)
	if got := operatorReadAuthorizationError(joined); got == ErrForbidden || !errors.Is(got, pgx.ErrNoRows) || !errors.Is(got, syscall.EIO) {
		t.Fatalf("mixed authorization read failure was normalized: %v", got)
	}
	if got := scanErr(joined); got == ErrNotFound || !errors.Is(got, pgx.ErrNoRows) || !errors.Is(got, syscall.EIO) {
		t.Fatalf("mixed resource read failure was normalized: %v", got)
	}
}

func TestOperatorReadFailureHasStaticTextAndUnwrapsCause(t *testing.T) {
	private := errors.New("OPERATOR_PRIVATE_QUERY_DETAIL")
	err := &operatorReadFailure{cause: private}
	if err.Error() != "operator read failed" || strings.Contains(err.Error(), private.Error()) {
		t.Fatalf("read failure exposed cause text: %q", err.Error())
	}
	if !errors.Is(err, private) {
		t.Fatal("read failure dropped the original cause")
	}
}

func TestRoleMatrixAndIdentifiers(t *testing.T) {
	tests := []struct {
		role auth.Role
		kind string
		want bool
	}{
		{auth.Role("support"), "account", true},
		{auth.Role("support"), "tunnels", false},
		{auth.Role("support"), "accounts", true},
		{auth.Role("support"), "account_sessions", false},
		{auth.Role("support"), "control_operations", false},
		{auth.Role("support"), "operators", false},
		{auth.Role("billing"), "account", true},
		{auth.Role("billing"), "accounts", true},
		{auth.Role("billing"), "control_operations", false},
		{auth.Role("billing"), "blocks", false},
		{auth.Role("operations"), "tunnels", true},
		{auth.Role("operations"), "machines", true},
		{auth.Role("operations"), "control_operations", true},
		{auth.Role("operations"), "accounts", false},
		{auth.Role("operations"), "account_ips", false},
		{auth.Role("admin"), "audit", true},
		{auth.Role("admin"), "nothing", false},
		{auth.Role("user"), "account", false},
		{auth.Role("user"), "search", false},
		{auth.Role("user"), "overview", false},
		{auth.Role("system_worker"), "machines", false},
	}
	for _, test := range tests {
		if got := allowed(test.role, test.kind); got != test.want {
			t.Errorf("allowed(%q,%q)=%v want %v", test.role, test.kind, got, test.want)
		}
	}
	for _, value := range []string{"usr_123", "team:abc", "resource/id", "aud.123"} {
		if !safeID(value) {
			t.Errorf("safeID(%q)=false", value)
		}
	}
	for _, value := range []string{"", "contains space", "x?y", "x\ny"} {
		if safeID(value) {
			t.Errorf("safeID(%q)=true", value)
		}
	}
}

func TestOperatorDTOsDoNotExposeSensitiveFields(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeOf(Billing{}),
		reflect.TypeOf(ControlOperation{}), reflect.TypeOf(MailFailure{}), reflect.TypeOf(Session{}), reflect.TypeOf(OperatorSession{}),
	} {
		for i := 0; i < typ.NumField(); i++ {
			name := strings.ToLower(typ.Field(i).Name)
			for _, forbidden := range []string{"providerid", "cipher", "secret", "token", "requesthash", "result", "error", "metadata", "endpoint", "connection", "config"} {
				if strings.Contains(name, forbidden) {
					t.Fatalf("%s exposes sensitive field %s", typ, typ.Field(i).Name)
				}
			}
		}
	}
}

func TestReadUsesCurrentDatabaseRole(t *testing.T) {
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
	t.Cleanup(func() { store.Close() }) // registered first, so it runs after the cleanups that use the store
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ReplaceAll(time.Now().UTC().Format("150405.000000000"), ".", "")
	actorID, accountID := "usr_operator_"+suffix, "usr_account_"+suffix
	if _, err := store.Pool().Exec(ctx, `INSERT INTO operator_accounts(id,email,password_hash,status,role) VALUES($1,$2,'unused test login','active','admin')`, actorID, actorID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `INSERT INTO users(id,workos_subject,primary_email,display_name,status,role) VALUES($1,$1,$2,'Customer','active','user')`, accountID, accountID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Pool().Exec(context.Background(), `DELETE FROM audit_events WHERE actor_user_id=$1 OR resource_id=$2`, actorID, accountID)
		store.Pool().Exec(context.Background(), `DELETE FROM operator_accounts WHERE id=$1 OR user_id=$2`, actorID, accountID)
		store.Pool().Exec(context.Background(), `DELETE FROM users WHERE id=$1`, accountID)
	})
	service := NewService(store)
	actor := auth.User{ID: actorID, Role: auth.Role("admin")}
	value, err := service.Read(ctx, actor, "account", accountID, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	account, ok := value.(AccountRecord)
	if !ok || account.ID != accountID || account.PrimaryEmail != accountID+"@example.test" {
		t.Fatalf("account=%#v", value)
	}
	// On a server with its own accounts an admin's authenticator is their account's.
	if _, err := store.Pool().Exec(ctx, `INSERT INTO operator_accounts(id,email,password_hash,role,user_id) VALUES($1,$2,'unused test login','admin',$3)`, "own_"+actorID, accountID+"@example.test", accountID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, `INSERT INTO user_totp(user_id,secret_cipher,confirmed_at) VALUES($1,'\x00',now())`, accountID); err != nil {
		t.Fatal(err)
	}
	listed, err := service.Read(ctx, actor, "operators", "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	enrolled := map[string]bool{}
	for _, o := range listed.(OperatorPage).Operators {
		enrolled[o.ID] = o.MFAEnrolled
	}
	if on, found := enrolled["own_"+actorID]; !on || !found || enrolled[actorID] {
		t.Fatalf("authenticators: %v", enrolled)
	}
	missing := "usr_missing_" + suffix
	if _, err := service.Read(ctx, actor, "account", missing, "", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing err=%v", err)
	}
	if _, err := store.Pool().Exec(ctx, `UPDATE operator_accounts SET status='disabled' WHERE id=$1`, actorID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Read(ctx, actor, "account", accountID, "", 1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("revoked role err=%v", err)
	}
	if _, err := service.Read(ctx, auth.User{ID: accountID, Role: auth.Role("admin")}, "account", accountID, "", 1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("forged role err=%v", err)
	}
}

// Operator management reads are for admins only: every other role is refused them by kind, before any query.
func TestOperatorManagementReadsAreAdminOnly(t *testing.T) {
	for _, kind := range []string{"operators", "operator_sessions"} {
		if !allowed("admin", kind) {
			t.Fatalf("admin cannot read %s", kind)
		}
		for _, role := range []string{"support", "billing", "operations", "user"} {
			if allowed(auth.Role(role), kind) {
				t.Fatalf("%s can read %s", role, kind)
			}
		}
	}
}
