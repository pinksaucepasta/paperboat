package operator

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Accounts and teams show a running ban with its reference, the status filters find them, an admin sees an account's recent
// sign-in addresses (with whether a running block covers each), and the IP blocks list pages through running and ended ones;
// nobody below admin reads addresses or blocks.
func TestBanFieldsRecentAddressesAndBlockList(t *testing.T) {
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
	opID, supportID, bannedID, freeID, team := "usr_bn_op_"+suffix, "usr_bn_sp_"+suffix, "usr_bn_b_"+suffix, "usr_bn_f_"+suffix, "bn-team-"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@example.test','x','active','admin'),($2,$2||'@example.test','x','active','support')`, opID, supportID)
	exec(`INSERT INTO users(id,workos_subject,primary_email,display_name,status,role) VALUES($1,$1,$1||'@example.test','Bn Banned','suspended','user'),($2,$2,$2||'@example.test','Bn Free','active','user')`, bannedID, freeID)
	exec(`INSERT INTO teams(team_id,owner_account,generation,suspended,suspended_at,suspended_by) VALUES($1,$2,2,true,now(),$2)`, team, bannedID)
	exec(`INSERT INTO bans(id,subject_kind,subject_id,reason,banned_by) VALUES('ban_u_'||$1,'user',$2,'ABUSE-17','operator_x'),('ban_t_'||$1,'team',$3,'ABUSE-17','operator_x')`, suffix, bannedID, team)
	for i, ip := range []string{"203.0.113.9", "198.51.100.4", "203.0.113.9"} {
		exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,client_ip,created_at) VALUES($1,$2,'user','user.signed_in','user',$2,$3,now()-($4||' minutes')::interval)`, "aud_bn_"+suffix+string(rune('a'+i)), bannedID, ip, fmt.Sprint(10-i))
	}
	exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,client_ip,created_at) VALUES($1,$2,'user','user.signed_in','user',$2,'127.0.0.1',now()-interval '30 minutes')`, "aud_bn_lo_"+suffix, bannedID)
	exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,client_ip) VALUES($1,$2,'user','user.signed_out','user',$2,'192.0.2.50')`, "aud_bn_out_"+suffix, bannedID)
	for i, kind := range []string{"device_sign_in.completed", "cli.approved", "api_token.signed_in", "recipe.session_started"} {
		exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,client_ip,created_at) VALUES($1,$2,'user',$3,'client_session','s',$4,now()-interval '20 minutes')`, fmt.Sprintf("aud_bn_k%d_%s", i, suffix), bannedID, kind, fmt.Sprintf("192.0.2.%d", 100+i))
	}
	exec(`INSERT INTO ip_blocks(id,cidr,reason,created_by,expires_at,revoked_at,revoked_by) VALUES
 ('ipb_bn1_'||$1,'203.0.113.0/24','blk:'||$1,'operator_x',NULL,NULL,NULL),
 ('ipb_bn2_'||$1,'2001:db8:bb::/48','blk:'||$1,'operator_x',now()+interval '1 day',NULL,NULL),
 ('ipb_bn3_'||$1,'192.0.2.0/24','blk:'||$1,'operator_x',NULL,now(),'operator_x'),
 ('ipb_bn4_'||$1,'192.0.3.0/24','blk:'||$1,'operator_x',now()-interval '1 hour',NULL,NULL)`, suffix)
	operationsID, blockedHost := "usr_bn_ox_"+suffix, "blocked-"+suffix
	exec(`INSERT INTO operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@example.test','x','active','operations')`, operationsID)
	exec(`INSERT INTO publication_blocks(hostname,blocked,reason,account_id,version) VALUES($1,true,$2,$3,4)`, blockedHost, "blk:"+suffix, bannedID)
	t.Cleanup(func() {
		bg := context.Background()
		store.Pool().Exec(bg, `DELETE FROM operator_accounts WHERE id=$1`, operationsID)
		store.Pool().Exec(bg, `DELETE FROM publication_blocks WHERE hostname=$1`, blockedHost)
		store.Pool().Exec(bg, `DELETE FROM ip_blocks WHERE reason=$1`, "blk:"+suffix)
		store.Pool().Exec(bg, `DELETE FROM bans WHERE subject_id IN ($1,$2)`, bannedID, team)
		store.Pool().Exec(bg, `DELETE FROM teams WHERE team_id=$1`, team)
		store.Pool().Exec(bg, `DELETE FROM users WHERE id IN ($1,$2)`, bannedID, freeID)
		store.Pool().Exec(bg, `DELETE FROM operator_accounts WHERE id IN ($1,$2)`, opID, supportID)
	})
	service := NewService(store)
	admin, support := auth.User{ID: opID, Role: auth.Role("admin")}, auth.User{ID: supportID, Role: auth.Role("support")}
	operations := auth.User{ID: operationsID, Role: auth.Role("operations")}
	filter := func(kv ...string) string {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v.Encode()
	}

	v, err := service.Read(ctx, support, "accounts", filter("q", "usr_bn_", "state", "banned"), "", 10)
	if err != nil || len(v.(AccountPage).Items) != 1 || v.(AccountPage).Items[0].ID != bannedID || v.(AccountPage).Items[0].BanReason != "ABUSE-17" || v.(AccountPage).Items[0].BannedAt == nil {
		t.Fatalf("the banned account in the list: %+v %v", v, err)
	}
	if v, err = service.Read(ctx, support, "account", bannedID, "", 10); err != nil || v.(AccountRecord).BanReason != "ABUSE-17" {
		t.Fatalf("account detail: %+v %v", v, err)
	}
	if v, err = service.Read(ctx, support, "account", freeID, "", 10); err != nil || v.(AccountRecord).BanReason != "" || v.(AccountRecord).BannedAt != nil {
		t.Fatalf("an account without a ban: %+v %v", v, err)
	}
	if v, err = service.Read(ctx, support, "teams", filter("q", team, "state", "banned"), "", 10); err != nil || len(v.(TeamPage).Items) != 1 || v.(TeamPage).Items[0].BanReason != "ABUSE-17" {
		t.Fatalf("the banned team in the list: %+v %v", v, err)
	}
	if v, err = service.Read(ctx, support, "team", team, "", 10); err != nil || v.(TeamRecord).BanReason != "ABUSE-17" {
		t.Fatalf("team detail: %+v %v", v, err)
	}

	// Recent addresses: grouped, newest first, only sign-in kinds, with the covering block marked; admin only.
	v, err = service.Read(ctx, admin, "account_ips", bannedID, "", 10)
	ips := v.(AccountIPs).IPs
	if err != nil || len(ips) != 7 || !ips[6].Own || ips[0].Own || ips[0].IP != "203.0.113.9" || ips[0].Count != 2 || !ips[0].Blocked || ips[1].IP != "198.51.100.4" || ips[1].Blocked {
		t.Fatalf("recent addresses: %+v %v", v, err)
	}
	for _, kind := range []string{"account_ips", "blocks"} {
		if _, err = service.Read(ctx, support, kind, "", "", 10); err == nil {
			t.Fatalf("a support operator read %s", kind)
		}
	}
	if _, err = service.Read(ctx, admin, "account_ips", "usr_missing_"+suffix, "", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("recent addresses of a missing account: %v", err)
	}

	// The block list: newest first, paged, with the running/ended filter.
	page, err := service.Read(ctx, admin, "blocks", filter("q", "blk:"+suffix), "", 1)
	first := page.(BlockPage)
	if err != nil || len(first.Items) != 1 || first.NextCursor == "" || first.Count() != 3 {
		t.Fatalf("first page: %+v %v", first, err)
	}
	rest, err := service.Read(ctx, admin, "blocks", filter("q", "blk:"+suffix), first.NextCursor, 100)
	if err != nil || rest.(BlockPage).NextCursor != "" {
		t.Fatalf("second page: %+v %v", rest, err)
	}
	ours := map[string]Block{}
	for _, b := range append(first.Items, rest.(BlockPage).Items...) {
		ours[strings.TrimSuffix(b.ID, suffix)] = b
	}
	if len(ours) != 3 || !ours["ipb_bn1_"].Running || ours["ipb_bn1_"].Kind != "ip" || !ours["ipb_bn2_"].Running {
		t.Fatalf("running blocks %+v", ours)
	}
	if address := ours["blocked-"]; address.Kind != "address" || address.Owner == nil || address.Owner.Email == "" || address.Revision != 4 {
		t.Fatalf("a blocked address: %+v", ours)
	}
	// Whoever may block an address but not a network sees the addresses alone.
	if v, err = service.Read(ctx, operations, "blocks", filter("q", "blk:"+suffix), "", 10); err != nil || v.(BlockPage).Count() != 1 || v.(BlockPage).Items[0].Kind != "address" {
		t.Fatalf("blocks for the operations role: %+v %v", v, err)
	}
	running, err := service.Read(ctx, admin, "blocks", "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range running.(BlockPage).Items {
		if !b.Running {
			t.Fatalf("an ended block in the running list: %+v", b)
		}
	}
	ended, err := service.Read(ctx, admin, "blocks", "state=ended", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range ended.(BlockPage).Items {
		if b.Running {
			t.Fatalf("a running block in the ended list: %+v", b)
		}
	}
	if _, err = service.Read(ctx, admin, "blocks", "state=weird", "", 10); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown state: %v", err)
	}
}
