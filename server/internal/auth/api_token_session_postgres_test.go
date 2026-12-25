package auth

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
)

// A CI job signs in with its token on every run and never signs out: no number of sign-ins stops the next one.
func TestAPITokenSignsInOnEveryRunPostgres(t *testing.T) {
	store := banTestStore(t)
	ctx := context.Background()
	cfg := config.Default()
	rates := cfg.RateLimits
	rates.SDKSessionBurst = 100
	planlimits.ConfigureSDKRates(rates)
	t.Cleanup(func() { planlimits.ConfigureSDKRates(cfg.RateLimits) })
	id := fmt.Sprintf("tokenruns%d", time.Now().UnixNano())
	secretHash := sha256.Sum256([]byte(id))
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.api_tokens(id,account_id,name,secret_hash,permissions,created_at,expires_at) VALUES($1,$1,'ci',$2,'{}',now(),now()+interval '1 day')`, id, secretHash[:]); err != nil {
		t.Fatal(err)
	}
	service := NewDeviceService(store, audit.NewWriter(store), cfg.CLIAuth, []string{"token-runs-hash-key"})
	for run := range 11 {
		if _, err := service.StartAPITokenSession(ctx, APITokenSessionRequest{TokenID: id, Account: id, Label: "ci", DeviceType: "container", OS: "linux"}); err != nil {
			t.Fatalf("run %d: %v", run+1, err)
		}
	}
}
