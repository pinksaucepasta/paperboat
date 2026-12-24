package browseraccess

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/limits"
)

func (f *privatePolicyFixture) useKey(secret, host, kind, id, route string) (Authorization, error) {
	return f.svc.AuthorizeAccessKey(f.ctx, AuthorizeRequest{Token: secret, Host: host, ResourceKind: kind, ResourceID: id, RouteID: route})
}

func (f *privatePolicyFixture) key(actor, kind, id, name string) CreatedAccessKey {
	f.t.Helper()
	key, err := f.svc.CreateAccessKey(f.ctx, actor, kind, id, name)
	if err != nil {
		f.t.Fatalf("create key on %s %s: %v", kind, id, err)
	}
	return key
}

func TestAccessKeysPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	f.pro()
	id, route, host := f.tunnel("keys", "private")
	otherID, otherRoute, otherHost := f.tunnel("keysother", "private")
	key := f.key(f.owner, "tunnel", id, "  deploy hook ")
	if key.Name != "deploy hook" || !strings.HasPrefix(key.Secret, "pbk_") || len(key.Secret) != 47 {
		t.Fatalf("created %q with a secret of %d characters", key.Name, len(key.Secret))
	}
	f.want("rows that hold the secret", "0", `SELECT count(*)::text FROM paperboat.access_keys k WHERE k::text LIKE '%'||$1||'%'`, key.Secret)
	f.want("the audit entry", "deploy hook tunnel false", `SELECT (metadata->>'access_key_name')||' '||resource_type||' '||(metadata::text LIKE '%pbk\_%')::text FROM paperboat.audit_events WHERE event_type='access_key.created' AND resource_id=$1`, id)

	grant, err := f.useKey(key.Secret, host, "tunnel", id, route)
	if err != nil || grant.AccessMode != "private" || !grant.AccessKey || grant.GrantID != key.ID || grant.OwnerAccountID != f.owner {
		t.Fatalf("the key's authorization = %#v, %v", grant, err)
	}
	if _, err = f.useKey(key.Secret, otherHost, "tunnel", otherID, otherRoute); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("the key opened another tunnel: %v", err)
	}
	if _, err = f.useKey(key.Secret+"x", host, "tunnel", id, route); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("a wrong key: %v", err)
	}

	// Last use is written once a minute at most.
	start := f.now
	used := func() time.Time {
		t.Helper()
		keys, err := f.svc.ListAccessKeys(f.ctx, f.owner, "tunnel", id)
		if err != nil || len(keys) != 1 || keys[0].LastUsedAt == nil || keys[0].Stopped {
			t.Fatalf("list = %+v, %v", keys, err)
		}
		return keys[0].LastUsedAt.UTC()
	}
	f.now = start.Add(30 * time.Second)
	if _, err = f.useKey(key.Secret, host, "tunnel", id, route); err != nil || !used().Equal(start) {
		t.Fatalf("used again within a minute: %v, %v", used(), err)
	}
	f.now = start.Add(time.Minute)
	if _, err = f.useKey(key.Secret, host, "tunnel", id, route); err != nil || !used().Equal(f.now) {
		t.Fatalf("used a minute later: %v, %v", used(), err)
	}

	// It works on in every access mode that is not open to anyone.
	team := f.paidTeam("keys", f.domain)
	f.bind(team, "tunnel", id, f.domain)
	f.exec(`UPDATE paperboat.tunnels SET access_mode='team',generation=generation+1 WHERE id=$1`, id)
	// A check never waits for the team's row, which every signed-in check of the team locks.
	held, err := f.store.SQL().BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = held.ExecContext(f.ctx, `SELECT 1 FROM paperboat.teams WHERE team_id=$1 FOR UPDATE`, team); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	for range 100 {
		if grant, err = f.useKey(key.Secret, host, "tunnel", id, route); err != nil || grant.AccessMode != "team" || grant.MembershipGeneration < 1 {
			t.Fatalf("on a team link: %#v, %v", grant, err)
		}
	}
	t.Logf("a check of a key on a team link takes %s", (time.Since(started) / 100).Round(10*time.Microsecond))
	_ = held.Rollback()
	f.exec(`UPDATE paperboat.tunnels SET access_mode='public',generation=generation+1 WHERE id=$1`, id)
	if _, err = f.useKey(key.Secret, host, "tunnel", id, route); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("a link open to anyone took a key: %v", err)
	}
	if _, err = f.set("tunnel", id, AudienceSpecificEmails, 0, "guest@partner.test"); err != nil {
		t.Fatal(err)
	}
	if grant, err = f.useKey(key.Secret, host, "tunnel", id, route); err != nil || !grant.NavigationGated || grant.AccessMode != "private" {
		t.Fatalf("on a public link with a list: %#v, %v", grant, err)
	}

	// Only who may change the link's access manages its keys.
	for _, account := range []string{f.listed, f.domain, f.other} {
		if _, err := f.svc.CreateAccessKey(f.ctx, account, "tunnel", id, "theirs"); !errors.Is(err, ErrNotAuthorized) {
			t.Errorf("%s created a key: %v", account, err)
		}
		if _, err := f.svc.ListAccessKeys(f.ctx, account, "tunnel", id); !errors.Is(err, ErrNotAuthorized) {
			t.Errorf("%s listed the keys: %v", account, err)
		}
		if err := f.svc.DeleteAccessKey(f.ctx, account, "tunnel", id, key.ID); !errors.Is(err, ErrNotAuthorized) {
			t.Errorf("%s deleted the key: %v", account, err)
		}
	}
	for _, name := range []string{"", " ", strings.Repeat("x", 65), "a\nb"} {
		if _, err := f.svc.CreateAccessKey(f.ctx, f.owner, "tunnel", id, name); !errors.Is(err, ErrInvalid) {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if _, err = f.svc.CreateAccessKey(f.ctx, f.owner, "tunnel", id, "deploy hook"); !errors.Is(err, ErrAccessKeyName) {
		t.Fatalf("a name used twice: %v", err)
	}
	for i := 1; i < limits.Teams().AccessKeysPerTunnel; i++ {
		f.key(f.owner, "tunnel", id, fmt.Sprint("key ", i))
	}
	if _, err = f.svc.CreateAccessKey(f.ctx, f.owner, "tunnel", id, "one more"); !errors.Is(err, ErrAccessKeyLimit) {
		t.Fatalf("past the limit: %v", err)
	}

	// Deleting it ends new requests and, at their next check, the open ones.
	if _, err = f.svc.AuthorizeGrant(f.ctx, key.ID, host, "tunnel", id, route); err != nil {
		t.Fatalf("the open stream's check: %v", err)
	}
	if err = f.svc.DeleteAccessKey(f.ctx, f.owner, "tunnel", otherID, key.ID); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("deleted through another tunnel: %v", err)
	}
	if err = f.svc.DeleteAccessKey(f.ctx, f.owner, "tunnel", id, key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.svc.AuthorizeGrant(f.ctx, key.ID, host, "tunnel", id, route); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("an open stream outlived its key: %v", err)
	}
	if _, err = f.useKey(key.Secret, host, "tunnel", id, route); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("a deleted key: %v", err)
	}
	f.want("delete audit entries", "1", `SELECT count(*)::text FROM paperboat.audit_events WHERE event_type='access_key.deleted' AND resource_id=$1`, id)
	f.exec(`UPDATE paperboat.tunnels SET deleted_at=now(),desired_state='deleted' WHERE id=$1`, id)
	f.want("keys of a deleted tunnel", "0", `SELECT count(*)::text FROM paperboat.access_keys WHERE resource_id=$1`, id)
}

// A team manager's key ends with their place in the team, and the others see that it stopped.
func TestAccessKeyEndsWithItsCreatorsRightPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	team := f.paidTeam("keycreator", f.domain)
	id, route, host := f.tunnelOwned("keycreator", "private", team)
	f.bind(team, "tunnel", id, f.owner, f.domain)
	f.exec(`UPDATE paperboat.team_members SET role='admin' WHERE team_id=$1 AND account_id=$2`, team, f.domain)
	key := f.key(f.domain, "tunnel", id, "theirs")
	if _, err := f.useKey(key.Secret, host, "tunnel", id, route); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.team_members SET active=false,membership_generation=membership_generation+1 WHERE team_id=$1 AND account_id=$2`, team, f.domain)
	if _, err := f.useKey(key.Secret, host, "tunnel", id, route); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("a key outlived its creator's place in the team: %v", err)
	}
	if _, err := f.svc.AuthorizeGrant(f.ctx, key.ID, host, "tunnel", id, route); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("an open stream outlived it: %v", err)
	}
	keys, err := f.svc.ListAccessKeys(f.ctx, f.owner, "tunnel", id)
	if err != nil || len(keys) != 1 || !keys[0].Stopped {
		t.Fatalf("list = %+v, %v; want it stopped", keys, err)
	}
	// It gives up its name, and does not come back with its creator.
	own := f.key(f.owner, "tunnel", id, "theirs")
	back := func(active bool) {
		f.exec(`UPDATE paperboat.team_members SET active=$3,membership_generation=membership_generation+1 WHERE team_id=$1 AND account_id=$2`, team, f.domain, active)
	}
	back(true)
	if _, err := f.useKey(key.Secret, host, "tunnel", id, route); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("a replaced key works again: %v", err)
	}
	// It gives up its place on a full link too; a live key does not.
	limits.SetForTest(t, limits.Team, func(l *limits.Limits) { l.AccessKeysPerTunnel = 2 })
	f.key(f.domain, "tunnel", id, "second")
	if _, err := f.svc.CreateAccessKey(f.ctx, f.owner, "tunnel", id, "third"); !errors.Is(err, ErrAccessKeyLimit) {
		t.Fatalf("past the limit: %v", err)
	}
	back(false)
	f.key(f.owner, "tunnel", id, "third")
	back(true)
	if keys, err := f.svc.ListAccessKeys(f.ctx, f.owner, "tunnel", id); err != nil || len(keys) != 2 || keys[0].Stopped || keys[1].Stopped {
		t.Fatalf("keys after the creator came back = %+v, %v; want the two live ones", keys, err)
	}
	// A closed account's keys end too.
	f.exec(`UPDATE paperboat.users SET status='suspended' WHERE id=$1`, f.owner)
	if _, err := f.useKey(own.Secret, host, "tunnel", id, route); !errors.Is(err, ErrNotAuthorized) {
		t.Fatalf("a key outlived its creator's account: %v", err)
	}
}

// A temporary tunnel's key goes on working when the tunnel is made permanent.
func TestAccessKeyStaysWhenATunnelIsMadeLastingPostgres(t *testing.T) {
	f := newPrivatePolicyFixture(t)
	f.pro()
	id, host := f.leased("keymove", "private", "")
	key := f.key(f.owner, "tunnel", id, "hook")
	if _, err := f.useKey(key.Secret, host, "tunnel", id, leasedRoute(id)); err != nil {
		t.Fatal(err)
	}
	if err := f.makeLasting(f.owner, id, "kept", "key-move-"+f.suffix); err != nil {
		t.Fatal(err)
	}
	if _, err := f.useKey(key.Secret, host, "tunnel", id, leasedRoute(id)); err != nil {
		t.Fatalf("after it was made permanent: %v", err)
	}
	if keys, err := f.svc.ListAccessKeys(f.ctx, f.owner, "tunnel", id); err != nil || len(keys) != 1 {
		t.Fatalf("the tunnel's keys = %+v, %v", keys, err)
	}
}
