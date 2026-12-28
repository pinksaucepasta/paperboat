package agenttokens

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

func TestRedirectAddresses(t *testing.T) {
	for address, want := range map[string]bool{
		"https://agent.example.test/callback": true, "http://127.0.0.1:1234/cb": true, "http://localhost/cb": true, "http://[::1]:9/cb": true, "com.example.editor:/callback": true, "com.example.editor://agent/callback": true, "editor://agent/callback": false, "smb://x/y": false, "ms-settings://x": false,
		"http://agent.example.test/cb": false, "javascript:alert(1)": false, "javascript://x/%0aalert(1)": false, "data:text/html,x": false, "intent://x/#Intent;end": false, "intent://x/y": false, "https://agent.example.test/#x": false,
		"https://user@agent.example.test/": false, "/callback": false, "": false, "editor:x": false,
	} {
		if got := validRedirect(address); got != want {
			t.Errorf("%q: %v", address, got)
		}
	}
	if !sameRedirect("http://127.0.0.1/cb", "http://127.0.0.1:5123/cb") || sameRedirect("http://127.0.0.1/cb", "http://127.0.0.1:5123/other") || sameRedirect("https://a.example.test/cb", "https://a.example.test:8443/cb") {
		t.Error("only the port on this computer may differ")
	}
}

func TestAnAgentGetsTokensOnce(t *testing.T) {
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
	defer store.Close()
	ctx := context.Background()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: store, Issuer: "https://api.example.test", ConsoleOrigin: "https://console.example.test", Resource: "https://api.example.test/v1/mcp"}
	user := "user_" + uuid.NewString()
	if _, err = store.Pool().Exec(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,display_name,status) VALUES($1,$1,$2,true,'Agent test','active')`, user, user+"@example.test"); err != nil {
		t.Fatal(err)
	}
	const redirect = "http://127.0.0.1:4567/cb"
	client, err := s.Register(ctx, "An\u202e agent", []string{"http://127.0.0.1/cb"})
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	ask := Ask{ClientID: client, RedirectURI: redirect, ResponseType: "code", State: "s", Challenge: base64.RawURLEncoding.EncodeToString(sum[:]), ChallengeMethod: "S256"}
	bad := ask
	bad.RedirectURI = "https://evil.example.test/cb"
	if _, err = s.Authorize(ctx, bad); !errors.Is(err, ErrRedirect) {
		t.Fatalf("an address nobody registered: %v", err)
	}
	plain := ask
	plain.ChallengeMethod = "plain"
	if back, err := s.Authorize(ctx, plain); err != nil || !strings.HasPrefix(back, redirect+"?") || !strings.Contains(back, "error=invalid_request") {
		t.Fatalf("without S256: %q %v", back, err)
	}
	code := func() string {
		t.Helper()
		page, err := s.Authorize(ctx, ask)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(page)
		id := u.Query().Get("request")
		if r, err := s.Request(ctx, id); err != nil || r.Name != "An agent" || r.Address != "http://127.0.0.1:4567" {
			t.Fatalf("%+v %v", r, err)
		}
		answer, err := s.Decide(ctx, id, user, true, []string{"tunnels", "machines", "tunnels"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Decide(ctx, id, user, true, nil); !errors.Is(err, ErrRequest) {
			t.Fatalf("deciding twice: %v", err)
		}
		u, _ = url.Parse(answer)
		if u.Query().Get("state") != "s" || u.Query().Get("iss") != s.Issuer {
			t.Fatalf("%q", answer)
		}
		return u.Query().Get("code")
	}
	const app = "com.example.editor:/callback"
	appClient, err := s.Register(ctx, "An app", []string{app})
	if err != nil {
		t.Fatal(err)
	}
	fromApp := ask
	fromApp.ClientID, fromApp.RedirectURI = appClient, app
	page, err := s.Authorize(ctx, fromApp)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(page)
	if r, err := s.Request(ctx, u.Query().Get("request")); err != nil || r.Address != app {
		t.Fatalf("an address without a host is shown whole: %+v %v", r, err)
	}
	refused := func(what string, err error) {
		t.Helper()
		var known *Error
		if !errors.As(err, &known) || known.Code != "invalid_grant" {
			t.Fatalf("%s: %v", what, err)
		}
	}
	c := code()
	_, err = s.Exchange(ctx, client, c, redirect, strings.Repeat("w", 43))
	refused("another verifier", err)
	narrow := signinrules.Default()
	narrow.SignInRanges = []string{"198.51.100.0/24"}
	rule := func(r signinrules.Rules) {
		t.Helper()
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return signinrules.Store(ctx, tx, r, "test") }); err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		_, _ = store.Pool().Exec(context.Background(), `DELETE FROM paperboat.installation_settings WHERE name='sign_in'`)
	}()
	rule(narrow)
	_, err = s.Exchange(ctx, client, c, redirect, verifier)
	refused("from outside the allowed networks", err)
	rule(signinrules.Default())
	first, err := s.Exchange(ctx, client, c, redirect, verifier)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := s.Verify(ctx, first.AccessToken)
	if err != nil || claims.Subject != user || claims.ClientID != client {
		t.Fatalf("%+v %v", claims, err)
	}
	// What the person ticked is what the agent starts with, under the name they saw, also when it first calls days later.
	if _, err = store.Pool().Exec(ctx, `UPDATE paperboat.agent_consents SET expires_at=now()-interval '2 days' WHERE id=$1`, claims.ConsentID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authorize(ctx, ask); err != nil { // removes old requests
		t.Fatal(err)
	}
	agents := &mcpauth.Authorizer{DB: store, Audit: audit.NewWriter(store), Revoker: s, MaxAge: time.Hour}
	if grant, err := agents.Grant(ctx, claims, "Another name"); err != nil || grant.ClientName != "An agent" || !slices.Equal(grant.WriteToolsets, []string{"machines", "tunnels"}) {
		t.Fatalf("grant %+v %v", grant, err)
	}
	if _, err = s.Verify(ctx, first.RefreshToken); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Fatalf("a refresh token opens nothing: %v", err)
	}
	_, err = s.Exchange(ctx, client, c, redirect, verifier)
	refused("the code again", err)
	if _, err = s.Verify(ctx, first.AccessToken); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Fatalf("a code used twice ends its tokens: %v", err)
	}
	checkAgentEvent := func(event, consent, actorType string) {
		t.Helper()
		rows, err := store.Pool().Query(ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,resource_id,coalesce(metadata->>'client_id','')
 FROM paperboat.audit_events WHERE event_type=$1 AND metadata->>'authorization_id'=$2`, event, consent)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var gotActorType, gotActorID, gotResult, gotResourceType, gotResourceID, gotClient string
			if err := rows.Scan(&gotActorType, &gotActorID, &gotResult, &gotResourceType, &gotResourceID, &gotClient); err != nil {
				t.Fatal(err)
			}
			if gotActorType != actorType || gotActorID != user || gotResult != "success" || gotResourceType != "user" || gotResourceID != user || gotClient != client {
				t.Fatalf("%s row = actor_type=%q actor_user_id=%q result=%q resource_type=%q resource_id=%q client_id=%q", event, gotActorType, gotActorID, gotResult, gotResourceType, gotResourceID, gotClient)
			}
			count++
		}
		if rows.Err() != nil || count != 1 {
			t.Fatalf("%s count for %s = %d, want 1 (%v)", event, consent, count, rows.Err())
		}
	}
	deniedPage, err := s.Authorize(ctx, ask)
	if err != nil {
		t.Fatal(err)
	}
	deniedURL, _ := url.Parse(deniedPage)
	deniedID := deniedURL.Query().Get("request")
	deniedBack, err := s.Decide(ctx, deniedID, user, false, nil)
	if err != nil || !strings.Contains(deniedBack, "error=access_denied") {
		t.Fatalf("refused decision: %q %v", deniedBack, err)
	}
	checkAgentEvent("agent.refused", deniedID, "user")

	first, err = s.Exchange(ctx, client, code(), redirect, verifier)
	if err != nil {
		t.Fatal(err)
	}
	refreshClaims, err := s.Verify(ctx, first.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Refresh(ctx, client, first.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Refresh(ctx, client, first.RefreshToken)
	refused("a refresh token again", err)
	if _, err = s.Verify(ctx, second.AccessToken); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Fatalf("a refresh token used twice ends the connection: %v", err)
	}
	checkAgentEvent("agent.token_reused", refreshClaims.ConsentID, "system")

	third, err := s.Exchange(ctx, client, code(), redirect, verifier)
	if err != nil {
		t.Fatal(err)
	}
	thirdClaims, err := s.Verify(ctx, third.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Revoke(ctx, third.AccessToken); err != nil {
		t.Fatal(err)
	}
	checkAgentEvent("agent.signed_out", thirdClaims.ConsentID, "system")
}
