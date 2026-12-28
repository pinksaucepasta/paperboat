package usermachines

import (
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/metering"
)

// A phone is online while its account wait is held, offline within seconds of its goodbye, and not at all by a goodbye
// it took back: a short switch to another app changes nothing.
func TestPhoneIsOnlineWhileItsAccountWaitIsHeldPostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	session := "app_presence_" + f.suffix
	addCLISession(t, f, session, f.account, "app")
	app := phoneID(session)
	runtime := metering.NewRuntimeRepository(f.store, 45*time.Second)
	online := func() bool {
		t.Helper()
		got, err := f.service.Phone(f.ctx, f.account, app)
		if err != nil {
			t.Fatal(err)
		}
		return got.Online
	}
	wait := func() {
		t.Helper()
		if err := runtime.TouchMachinePresence(f.ctx, session); err != nil {
			t.Fatal(err)
		}
		if err := runtime.FlushPresence(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	sweep := func(later time.Duration) {
		t.Helper()
		f.service.now = func() time.Time { return time.Now().Add(later) }
		defer func() { f.service.now = time.Now }()
		if err := f.service.sweepStaleMachines(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	goodbye := func() {
		t.Helper()
		runtime.ForgetPresence(session)
		if err := f.service.SetPhoneDevice(f.ctx, f.account, session, app, PhoneDevice{Offline: true}); err != nil {
			t.Fatal(err)
		}
	}

	if online() {
		t.Fatal("a phone that never waited is online")
	}
	wait()
	sweep(0)
	if !online() {
		t.Fatal("a phone holding its wait is offline")
	}
	goodbye()
	wait() // back within the grace
	sweep(phoneGoodbyeGrace + time.Second)
	if !online() {
		t.Fatal("a phone that came back is offline")
	}
	goodbye()
	sweep(0)
	if !online() {
		t.Fatal("a goodbye took the phone offline before the grace for a short switch")
	}
	sweep(phoneGoodbyeGrace + time.Second)
	if online() {
		t.Fatal("a phone that said goodbye is still online")
	}
	goodbye() // once offline, a goodbye does not bring it back
	if online() {
		t.Fatal("a second goodbye brought the phone online")
	}

	// A killed app says nothing: it goes when the process that held its wait is gone, or the wait is let go.
	wait()
	if _, err := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.phones SET presence_server='gone_'||$1 WHERE id=$2`, f.suffix, app); err != nil {
		t.Fatal(err)
	}
	sweep(0)
	if online() {
		t.Fatal("the phone of a server process that is gone is online")
	}

	err := f.service.SetPhoneDevice(f.ctx, f.account, session, app, PhoneDevice{Offline: true, Model: "Pixel"})
	if !errors.Is(err, ErrInvalidPhoneDevice) {
		t.Fatalf("a goodbye with a report = %v", err)
	}
}
