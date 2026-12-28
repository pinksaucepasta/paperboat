package usermachines

import (
	"context"
	"testing"
	"time"
)

// A phone that reports an address while files wait for it is woken at once, not at the next send; the same address
// reported again wakes nothing.
func TestPhoneIsWokenWhenItReportsAnAddressWhileFilesWaitPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	session := "app_wake_" + f.suffix
	addCLISession(t, f, session, f.account, "app")
	app := phoneID(session)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.phone_deliveries WHERE phone_id=$1`, app)
	})
	woken := make(chan string, 4)
	f.service.ConfigurePhoneWaker(func(_ context.Context, _, at string) (bool, error) {
		woken <- at
		return false, nil
	})
	report := func(address string) {
		t.Helper()
		if err := f.service.SetPhoneDevice(f.ctx, f.account, session, app, PhoneDevice{PushAddress: address}); err != nil {
			t.Fatal(err)
		}
	}
	quiet := func(why string) {
		t.Helper()
		select {
		case at := <-woken:
			t.Fatalf("%s woke the phone at %s", why, at)
		case <-time.After(300 * time.Millisecond):
		}
	}
	wakes := func(why, address string) {
		t.Helper()
		select {
		case at := <-woken:
			if at != address {
				t.Fatalf("%s woke %s, want %s", why, at, address)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not wake the phone", why)
		}
	}
	const first, second = "https://fcm.googleapis.com/fcm/send/first", "https://fcm.googleapis.com/fcm/send/second"

	report(first)
	quiet("an address with nothing waiting")
	if _, err := f.store.SQL().ExecContext(f.ctx, `INSERT INTO paperboat.phone_deliveries(id,user_id,phone_id,source_machine_id,batch_id,file_count,total_bytes,created_at,expires_at,kept_at)
VALUES('delivery_wake_'||$1,$2,$3,$4,'b',1,1,now(),now()+interval '1 hour',now())`, f.suffix, f.account, app, f.machine); err != nil {
		t.Fatal(err)
	}
	report(first)
	quiet("the address the server already has")
	report(second)
	wakes("a new address", second)
	report("")
	quiet("a report without an address")

	// The push service no longer knows it: the address goes, and the app is told the server has none.
	missing := func() bool {
		t.Helper()
		got, err := f.service.PushAddressMissing(f.ctx, f.account, session)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if missing() {
		t.Fatal("a phone with an address is told it has none")
	}
	f.service.ConfigurePhoneWaker(func(context.Context, string, string) (bool, error) { return true, nil })
	f.service.wake(f.ctx, app, second)
	if !missing() {
		t.Fatal("a gone address was kept")
	}
}
