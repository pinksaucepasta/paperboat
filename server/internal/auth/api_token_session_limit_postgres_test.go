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

type tokenSessions struct {
	t       *testing.T
	id      string
	exec    func(string, ...any)
	service *DeviceService
}

// newTokenSessions makes an account with one API token that allows perToken sign-ins at once.
func newTokenSessions(t *testing.T, perToken int) tokenSessions {
	store := banTestStore(t)
	cfg := config.Default()
	limits, rates := cfg.Billing.Limits, cfg.RateLimits
	limits.SDK.SessionsPerToken = perToken
	rates.SDKSessionBurst = 100
	planlimits.Configure(limits, "")
	planlimits.ConfigureSDKRates(rates)
	t.Cleanup(func() { planlimits.Configure(cfg.Billing.Limits, ""); planlimits.ConfigureSDKRates(cfg.RateLimits) })
	f := tokenSessions{t: t, id: fmt.Sprintf("sdklimit%d", time.Now().UnixNano()), service: NewDeviceService(store, audit.NewWriter(store), cfg.CLIAuth, []string{"sdk-limit-hash-key"})}
	f.exec = func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(context.Background(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	secretHash := sha256.Sum256([]byte(f.id))
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, f.id)
	f.exec(`INSERT INTO paperboat.api_tokens(id,account_id,name,secret_hash,permissions,created_at,expires_at) VALUES($1,$1,'sdk',$2,'{}',now(),now()+interval '1 day')`, f.id, secretHash[:])
	return f
}

func (f tokenSessions) start(when string) TokenSet {
	f.t.Helper()
	out, err := f.service.StartAPITokenSession(context.Background(), APITokenSessionRequest{TokenID: f.id, Account: f.id, Label: "sdk", DeviceType: "container", OS: "linux"})
	if err != nil {
		f.t.Fatalf("a sign-in %s: %v", when, err)
	}
	return out
}

func (f tokenSessions) refused(when string) {
	f.t.Helper()
	var limit *planlimits.SDKLimitError
	if _, err := f.service.StartAPITokenSession(context.Background(), APITokenSessionRequest{TokenID: f.id, Account: f.id, Label: "sdk", DeviceType: "container", OS: "linux"}); !errors.As(err, &limit) || !limit.Full {
		f.t.Fatalf("a sign-in %s: %v", when, err)
	}
}

// A token's session holds its place while its refresh or its access token works, and no longer.
func TestAPITokenSessionLimitCountsUsableSessionsPostgres(t *testing.T) {
	f := newTokenSessions(t, 1)
	first := f.start("within the limit")
	expire := func(table, by string) {
		t.Helper()
		f.exec(`UPDATE paperboat.`+table+` SET created_at=now()-interval '2 hours',expires_at=now()+$2::interval WHERE cli_client_session_id=$1`, first.CLIClientSessionID, by)
	}
	f.refused("beside a live one")
	expire("cli_access_tokens", "-1 second")
	f.refused("beside one that can still refresh")
	expire("cli_access_tokens", "1 hour")
	expire("cli_refresh_tokens", "-1 second")
	f.refused("beside one whose access token still works")
	expire("cli_access_tokens", "-1 second")
	f.start("beside an expired one")
	if _, err := f.service.Refresh(context.Background(), first.RefreshToken, ""); err == nil {
		t.Fatal("the expired session came back")
	}
}

// A CI job signs in on every run and never signs out: the runs go on, and at the limit a sign-in nobody used for a day
// makes room. One used since, or a paired machine's, does not.
func TestAPITokenSignInTakesThePlaceOfAnIdleOnePostgres(t *testing.T) {
	runs := newTokenSessions(t, config.Default().Billing.Limits.SDK.SessionsPerToken)
	for i := range 11 {
		runs.start(fmt.Sprint("of run ", i+1))
	}

	f := newTokenSessions(t, 2)
	idle, paired := f.start("within the limit"), f.start("within the limit")
	unused := func(session, since string) {
		t.Helper()
		f.exec(`UPDATE paperboat.cli_client_sessions SET created_at=now()-interval '30 days',last_used_at=now()-$2::interval WHERE id=$1`, session, since)
	}
	unused(idle.CLIClientSessionID, "23 hours")
	unused(paired.CLIClientSessionID, "20 days")
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state) VALUES($1,$1,$1,'linux','amd64','/w','online','occupied')`, f.id)
	f.exec(`UPDATE paperboat.cli_client_sessions SET user_machine_id=$2 WHERE id=$1`, paired.CLIClientSessionID, f.id)
	f.refused("beside a recently used one and a paired machine's")
	unused(idle.CLIClientSessionID, "25 hours")
	f.start("in the place of the idle one")
	if _, err := f.service.Refresh(context.Background(), idle.RefreshToken, ""); err == nil {
		t.Fatal("the idle sign-in still works")
	}
	if _, err := f.service.Refresh(context.Background(), paired.RefreshToken, ""); err != nil {
		t.Fatalf("the paired machine's sign-in ended: %v", err)
	}
	f.refused("beside a new one and a paired machine's")
}
