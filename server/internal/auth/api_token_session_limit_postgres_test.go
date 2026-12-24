package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

// A token's session holds its place while its refresh or its access token works, and no longer.
func TestAPITokenSessionLimitCountsUsableSessionsPostgres(t *testing.T) {
	store := banTestStore(t)
	ctx := context.Background()
	id := fmt.Sprintf("sdklimit%d", time.Now().UnixNano())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	secretHash := sha256.Sum256([]byte(id))
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, id)
	exec(`INSERT INTO paperboat.api_tokens(id,account_id,name,secret_hash,permissions,created_at,expires_at) VALUES($1,$1,'sdk',$2,'{}',now(),now()+interval '1 day')`, id, secretHash[:])
	cfg := config.Default()
	limits := cfg.Billing.Limits
	limits.SDK.SessionsPerToken = 1
	planlimits.Configure(limits, "")
	t.Cleanup(func() { planlimits.Configure(cfg.Billing.Limits, "") })
	service := NewDeviceService(store, audit.NewWriter(store), cfg.CLIAuth, []string{"sdk-limit-hash-key"})
	start := func() (TokenSet, error) {
		return service.StartAPITokenSession(ctx, APITokenSessionRequest{TokenID: id, Account: id, Label: "sdk", DeviceType: "container", OS: "linux"})
	}
	refused := func(when string) {
		t.Helper()
		var limit *planlimits.SDKLimitError
		if _, err := start(); !errors.As(err, &limit) {
			t.Fatalf("a second session %s: %v", when, err)
		}
	}
	first, err := start()
	if err != nil {
		t.Fatal(err)
	}
	expire := func(table, by string) {
		t.Helper()
		exec(`UPDATE paperboat.`+table+` SET created_at=now()-interval '2 hours',expires_at=now()+$2::interval WHERE cli_client_session_id=$1`, first.CLIClientSessionID, by)
	}
	refused("beside a live one")
	expire("cli_access_tokens", "-1 second")
	refused("beside one that can still refresh")
	expire("cli_access_tokens", "1 hour")
	expire("cli_refresh_tokens", "-1 second")
	refused("beside one whose access token still works")
	expire("cli_access_tokens", "-1 second")
	if _, err := start(); err != nil {
		t.Fatalf("a session beside an expired one: %v", err)
	}
	if _, err := service.Refresh(ctx, first.RefreshToken, ""); err == nil {
		t.Fatal("the expired session came back")
	}
}
