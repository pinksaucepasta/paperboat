package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
)

// Email and password go together, and nothing says which of them is wrong: an unknown address, the first operator's while
// the setup is still open, an invited operator's and an operator's own get the same answer. No request takes the email alone.
func TestOperatorSignInDoesNotRevealWhetherTheAccountExists(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	hash, err := credentials.HashPassword(t.Context(), "a sufficiently long operator password")
	if err != nil {
		t.Fatal(err)
	}
	made := fmt.Sprint(time.Now().UnixNano())
	known, invited, first := "known-"+made+"@example.test", "invited-"+made+"@example.test", "first-"+made+"@example.test"
	for email, password := range map[string]string{known: hash, invited: "!"} {
		if _, err = store.Pool().Exec(t.Context(), `INSERT INTO paperboat.operator_accounts(id,email,role,password_hash,status) VALUES($1,$1,'support',$2,'active')`, email, password); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = store.Pool().Exec(context.Background(), `DELETE FROM paperboat.operator_accounts WHERE id=$1`, email)
		})
	}
	mux := http.NewServeMux()
	registerOperatorAuthentication(mux, Options{OperatorAuth: &operatorauth.Service{Store: store, BootstrapEmail: first, SecretKey: "operator-test-encryption-key"}})
	ask := func(path, email string) (int, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(`{"email":"`+email+`","password":"not the password"}`)))
		var answer struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		return rec.Code, answer.Error.Code + ": " + answer.Error.Message
	}
	status, said := ask("/v1/operator/login", known)
	if status != http.StatusUnauthorized || !strings.HasPrefix(said, "invalid_credentials: ") {
		t.Fatalf("a wrong password: %d %s", status, said)
	}
	for _, email := range []string{"unknown-" + made + "@example.test", "nobody", invited, first} {
		if otherStatus, other := ask("/v1/operator/login", email); otherStatus != status || other != said {
			t.Errorf("%s answers %d %s, a wrong password %d %s", email, otherStatus, other, status, said)
		}
	}
	if status, _ := ask("/v1/operator/email", known); status != http.StatusNotFound {
		t.Errorf("the email alone is still answered: %d", status)
	}
}

// Every session cookie is Secure whatever the public URL scheme (the guest terminal cookie too).
func TestOperatorCookiesAreAlwaysSecure(t *testing.T) {
	rec := httptest.NewRecorder()
	setOperatorCookie(rec, operatorauth.Session{Token: "t", ExpiresAt: time.Now().Add(time.Hour)})
	clearOperatorCookie(rec)
	cookies := rec.Result().Cookies()
	if len(cookies) != 2 || !cookies[0].Secure || !cookies[1].Secure {
		t.Fatalf("cookies: %+v", cookies)
	}
}
