package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// A phone's machine id belongs to its installation and account: it and the phone's name last over sign-out and sign-in,
// and another account on the same phone gets its own. The id gives no access: a signed-out phone is gone, no other
// account finds it, and what waited is there after the next sign-in, unless the phone was removed from the account.
func TestPhoneKeepsItsMachineIDPostgres(t *testing.T) {
	store, router := newAuthIntegrationRouter(t)
	mine := loginCookies(t, router, "workos_phone_id:phone-id@example.com:Phone")
	theirs := loginCookies(t, router, "workos_phone_id_2:phone-id-2@example.com:Other")
	account, other := userIDByEmail(t, store, "phone-id@example.com"), userIDByEmail(t, store, "phone-id-2@example.com")
	scopes := []string{"account:read", "machines:read", "machines:connect", "session:refresh", "previews:read", "tunnels:read", "inbox:share"}
	signIn := func(cookies []*http.Cookie, installation, name string) tokenResponse {
		t.Helper()
		return approveDevice(t, router, cookies, requestDevice(t, router, map[string]any{"client_id": "paperboat", "client_label": name,
			"device_type": "app", "os": "android", "scopes": scopes, "installation_id": installation}))
	}
	request := func(method, path, bearer string, cookies []*http.Cookie) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		} else {
			addCookies(r, cookies)
			r.Header.Set(auth.CSRFHeaderName, csrfCookie(t, cookies))
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code >= 300 {
			t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body)
		}
	}
	machines := usermachines.New(store, audit.NewWriter(store), usermachines.Policy{}, nil)
	ctx := context.Background()

	const phone = "installation-phone-id-1"
	first := signIn(mine, phone, "Pixel")
	if !strings.HasPrefix(first.MachineID, "machine_") {
		t.Fatalf("machine id = %q", first.MachineID)
	}
	if _, err := machines.RenameApp(ctx, account, first.MachineID, "Pocket", 120); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().Exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online) VALUES('um_phone_id',$1,'env_phone_id','linux','amd64','/w','online','occupied',true)`, account); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SQL().Exec(`INSERT INTO paperboat.phone_deliveries(id,user_id,phone_id,source_machine_id,batch_id,file_count,total_bytes,created_at,expires_at) VALUES('delivery_phone_id',$1,$2,'um_phone_id','b',1,1,now(),$3)`, account, first.MachineID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	request(http.MethodPost, "/v1/auth/token/revoke", first.AccessToken, nil)
	for user, session := range map[string]string{account: first.CLIClientSessionID, other: first.CLIClientSessionID} {
		if _, err := machines.GetApp(ctx, user, first.MachineID); !errors.Is(err, usermachines.ErrNotFound) {
			t.Fatalf("a signed-out phone is still found: %v", err)
		}
		if _, err := machines.PhoneOf(ctx, user, session); !errors.Is(err, usermachines.ErrNotFound) {
			t.Fatalf("a signed-out session still acts as its phone: %v", err)
		}
	}

	again := signIn(mine, phone, "Pixel")
	if again.MachineID != first.MachineID || again.CLIClientSessionID == first.CLIClientSessionID {
		t.Fatalf("signing in again: %+v, was %+v; want the same machine and a new session", again, first)
	}
	if app, err := machines.GetApp(ctx, account, first.MachineID); err != nil || app.Label != "Pocket" {
		t.Fatalf("after signing in again: %+v, %v; want the chosen name", app, err)
	}
	if _, err := machines.GetApp(ctx, other, first.MachineID); !errors.Is(err, usermachines.ErrNotFound) {
		t.Fatalf("another account finds the phone: %v", err)
	}
	if list, err := machines.AppDeliveries(ctx, account, again.CLIClientSessionID); err != nil || len(list) != 1 {
		t.Fatalf("what waited over the sign-out: %+v, %v", list, err)
	}
	if theirsToo := signIn(theirs, phone, "Pixel"); theirsToo.MachineID == first.MachineID || theirsToo.MachineID == "" {
		t.Fatalf("another account on the same phone got %q", theirsToo.MachineID)
	}
	if list, err := machines.AppDeliveries(ctx, account, again.CLIClientSessionID); err != nil || len(list) != 1 {
		t.Fatalf("another account's sign-in on the phone took what waits: %+v, %v", list, err)
	}
	if second := signIn(mine, "installation-phone-id-2", "Pixel"); second.MachineID == first.MachineID {
		t.Fatal("two phones share an id")
	}
	if named := signIn(mine, phone, "Travel phone"); named.MachineID != first.MachineID {
		t.Fatal("a new name gave a new id")
	} else if app, err := machines.GetApp(ctx, account, first.MachineID); err != nil || app.Label != "Travel phone" {
		t.Fatalf("a name typed at sign-in: %+v, %v", app, err)
	} else {
		request(http.MethodDelete, "/v1/auth/cli-client-sessions/"+named.CLIClientSessionID, "", mine)
	}
	back := signIn(mine, phone, "Travel phone")
	if list, err := machines.AppDeliveries(ctx, account, back.CLIClientSessionID); err != nil || len(list) != 0 {
		t.Fatalf("removing the phone kept what waited: %+v, %v", list, err)
	}
}
