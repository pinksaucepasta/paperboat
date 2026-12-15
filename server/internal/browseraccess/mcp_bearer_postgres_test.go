package browseraccess

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth/mcpauthtest"
)

type mcpNoRevoker struct{}

func (mcpNoRevoker) RevokeWorkOSAuthorizedApplication(context.Context, string, string) error {
	return nil
}

func TestMCPBearerAuthorizationOnPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() }) // the first cleanup runs last: later cleanups still use store
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, member, outsider := "usr_mb_owner_"+suffix, "usr_mb_member_"+suffix, "usr_mb_outsider_"+suffix
	tunnel, route, machine, team := "tun_mb_"+suffix, "rte_mb_"+suffix, "host_mb_"+suffix, "team_mb_"+suffix
	host := uuid.NewString() + ".tunnels.example.test"
	other := uuid.NewString() + ".tunnels.example.test"
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.billing_workspaces WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id IN($1,$2,$3)`, owner, member, outsider)
	})
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@test.invalid','active'),($2,$2,$2||'@test.invalid','active'),($3,$3,$3||'@test.invalid','active')`, owner, member, outsider)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$3,'mcp-host','linux','amd64','/workspace','offline','released')`, machine, owner, "env_"+suffix)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,created_at,updated_at) VALUES($1,$2,$1,'active','private',3,$3,$4,$5,$2,$6,$6)`, tunnel, owner, "endpoint_"+strings.TrimSuffix(host, ".tunnels.example.test"), "https://"+host, machine, now)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,origin_scheme,origin_address,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at) VALUES($1,$2,'web','http','catch_all','http','127.0.0.1:3000',7,'active',$3,$3,$4,$4)`, route, tunnel, owner, now)
	exec(`INSERT INTO paperboat.mcp_servers(tunnel_id,path) VALUES($1,'/mcp')`, tunnel)

	issuer := mcpauthtest.New(t)
	svc, err := NewService(store, "https://login.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.AuthorizeMCPBearer(ctx, "token", host, "tunnel", tunnel, route); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("OAuth path switched off: %v, want ErrNotAuthorized", err)
	}
	if _, err = svc.MCPServerMetadata(ctx, host); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("metadata with the OAuth path switched off: %v, want ErrNotAuthorized", err)
	}
	svc.SetMCPOAuth(&MCPOAuth{
		Verifier:   mcpauth.NewVerifier(issuer.URL, "https://api.example.test/v1/mcp", nil),
		Authorizer: &mcpauth.Authorizer{DB: store, Audit: audit.NewWriter(store), Revoker: mcpNoRevoker{}, MaxAge: time.Hour},
	})
	resource := "https://" + host + "/mcp"
	token := func(subject, aud string, change ...func(jwt.MapClaims)) string {
		claims := issuer.Claims(subject, aud)
		for _, apply := range change {
			apply(claims)
		}
		return issuer.Token(t, claims)
	}
	bearer := func(tok string) (Authorization, error) {
		return svc.AuthorizeMCPBearer(ctx, tok, host, "tunnel", tunnel, route)
	}

	meta, err := svc.MCPServerMetadata(ctx, host)
	if err != nil || meta.Path != "/mcp" || meta.Resource != resource || meta.AuthorizationServer != issuer.URL {
		t.Fatalf("metadata = %+v, %v", meta, err)
	}
	if _, err = svc.MCPServerMetadata(ctx, other); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("metadata of an address no MCP server has: %v, want ErrNotAuthorized", err)
	}

	// The owner's token for this server is admitted, and again on a retry with the same token.
	ownerToken := token(owner, resource)
	for range 2 {
		got, err := bearer(ownerToken)
		if err != nil || got.AccountID != owner || got.ResourceID != tunnel || got.AccessMode != "private" || !got.ExpiresAt.After(now) || got.ExpiresAt.After(time.Now().Add(6*time.Minute)) {
			t.Fatalf("owner's token: %+v, %v", got, err)
		}
	}

	// Tokens that do not name this server, or are not tokens, are an expired sign-in (the edge answers with the OAuth challenge).
	for name, tok := range map[string]string{
		"no token":             "",
		"garbage":              "not.a.jwt",
		"audience of a host":   token(owner, "https://"+other+"/mcp"),
		"audience of a path":   token(owner, "https://"+host+"/other"),
		"audience without mcp": token(owner, "https://"+host),
		"expired":              token(owner, resource, func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() }),
		"another issuer":       token(owner, resource, func(c jwt.MapClaims) { c["iss"] = "https://other.authkit.example.test" }),
	} {
		if _, err := bearer(tok); !errors.Is(err, ErrExpired) {
			t.Errorf("%s: %v, want ErrExpired", name, err)
		}
	}

	// A valid token of someone without access, or without a Paperboat account, is refused as such.
	if _, err := bearer(token(outsider, resource)); !errors.Is(err, ErrAccessDenied) {
		t.Errorf("non-member's valid token: %v, want ErrAccessDenied", err)
	}
	if _, err := bearer(token(member, resource)); !errors.Is(err, ErrAccessDenied) {
		t.Errorf("team member before any grant: %v, want ErrAccessDenied", err)
	}
	if _, err := bearer(token("user_without_account_"+suffix, resource)); !errors.Is(err, ErrAccessDenied) {
		t.Errorf("token of a sign-in without an account: %v, want ErrAccessDenied", err)
	}

	// Another tunnel's ID, address or kind never borrows this server's authorization.
	if _, err := svc.AuthorizeMCPBearer(ctx, ownerToken, other, "tunnel", tunnel, route); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("token used on another address: %v, want ErrNotAuthorized", err)
	}
	if _, err := svc.AuthorizeMCPBearer(ctx, ownerToken, host, "preview", tunnel, route); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("token used for a preview: %v, want ErrNotAuthorized", err)
	}

	// A team member granted use of the server is admitted with their own token; revoking the grant ends it.
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'member',true)`, team, owner, member)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'tunnel',$2,$3)`, team, tunnel, owner)
	exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'tunnel',$3,'use',1,true),($1,$4,'tunnel',$3,'use',1,true)`, team, member, tunnel, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',2,$3,$4)`, "bw_"+team, team, now.Add(-time.Hour), now.Add(time.Hour))
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, machine, team)
	memberToken := token(member, resource)
	if got, err := bearer(memberToken); err != nil || got.AccountID != member || got.ResourceID != tunnel {
		t.Fatalf("granted member's token: %+v, %v", got, err)
	}
	if got, err := bearer(token(outsider, resource)); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("non-member's token beside a team grant: %+v, %v, want ErrAccessDenied", got, err)
	}
	exec(`UPDATE paperboat.team_resource_grants SET active=false,generation=generation+1 WHERE team_id=$1 AND account_id=$2`, team, member)
	if _, err := bearer(memberToken); !errors.Is(err, ErrAccessDenied) {
		t.Errorf("member's token after the grant was revoked: %v, want ErrAccessDenied", err)
	}

	// Ending the client's authorization ends its tokens, however valid they look.
	exec(`UPDATE paperboat.mcp_authorizations SET revoked_at=now() WHERE consent_id=$1`, "app_consent_"+owner)
	if _, err := bearer(ownerToken); !errors.Is(err, ErrExpired) {
		t.Errorf("token of a revoked authorization: %v, want ErrExpired", err)
	}
	// A stopped server admits nobody and has no OAuth metadata.
	exec(`UPDATE paperboat.tunnels SET desired_state='paused' WHERE id=$1`, tunnel)
	if _, err := bearer(token(owner, resource)); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("paused server: %v, want ErrNotAuthorized", err)
	}
	if _, err := svc.MCPServerMetadata(ctx, host); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("metadata of a paused server: %v, want ErrNotAuthorized", err)
	}
}
