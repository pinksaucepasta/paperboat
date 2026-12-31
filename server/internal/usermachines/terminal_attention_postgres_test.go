package usermachines

import (
	"context"
	"testing"
	"time"
)

// A terminal that needs its owner wakes the owner's phone once, tells it which terminal and no more, and stops telling
// when it was seen. A phone whose person wants no such notices is neither woken nor told.
func TestTerminalThatNeedsItsOwnerWakesTheirPhonePostgres(t *testing.T) {
	f, _, _ := newWorkspaceDescriptorFixture(t)
	session, terminal := "app_attention_"+f.suffix, "terminal_attention_"+f.suffix
	addCLISession(t, f, session, f.account, "app")
	app := phoneID(session)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,name,owner_account,desired_state,runtime_state) VALUES($1,$2,'claude',$3,'open','running')`, terminal, f.machine, f.account)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, terminal)
	})
	woken := make(chan string, 4)
	f.service.ConfigurePhoneWaker(func(_ context.Context, phone, _ string) (bool, error) {
		woken <- phone
		return false, nil
	})
	device := func(d PhoneDevice) {
		t.Helper()
		if err := f.service.SetPhoneDevice(f.ctx, f.account, session, app, d); err != nil {
			t.Fatal(err)
		}
	}
	device(PhoneDevice{PushAddress: "https://fcm.googleapis.com/fcm/send/attention"})
	state := "running"
	report := func(attention string, wakes bool) {
		t.Helper()
		if _, err := f.service.RecordTerminalStates(f.ctx, "env_"+f.suffix, f.machine, false, []TerminalStateObservation{{ID: terminal, State: state, Attention: attention}}); err != nil {
			t.Fatal(err)
		}
		select {
		case phone := <-woken:
			if !wakes || phone != app {
				t.Fatalf("%q woke %s", attention, phone)
			}
		case <-time.After(500 * time.Millisecond):
			if wakes {
				t.Fatalf("%q woke nobody", attention)
			}
		}
	}
	told := func(want string) {
		t.Helper()
		got, err := f.service.PhoneTerminals(f.ctx, f.account, session)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" && len(got) == 0 {
			return
		}
		if len(got) != 1 || got[0].ID != terminal || got[0].State != want || got[0].MachineID != f.machine || got[0].Since.IsZero() || got[0].Workspace != "personal" {
			t.Fatalf("told %+v, want %q", got, want)
		}
	}
	later := func() {
		exec(`UPDATE paperboat.user_machine_terminal_sessions SET attention_at=attention_at-interval '1 minute' WHERE id=$1`, terminal)
	}
	report("", false)
	told("")
	report("needs_you", true)
	told("needs_you")
	report("needs_you", false) // the same again
	report("", false)          // seen
	told("")
	report("needs_you", false) // too soon after the last, whatever the machine says
	told("")
	later()
	report("needs_you", true) // held back, not lost
	told("needs_you")
	later()
	report("done", true)
	report("needs_you", false)
	later()
	report("needs_you", true)
	report("", false)
	later()
	report("done", true)
	told("done")

	off, on := false, true
	device(PhoneDevice{TerminalNotices: &off})
	device(PhoneDevice{Model: "Pixel"}) // a report without the choice keeps it
	told("")
	report("", false)
	later()
	report("needs_you", false)
	device(PhoneDevice{TerminalNotices: &on})
	told("needs_you")

	report("", false)
	later()
	state = "exited"
	report("done", false)
	told("")

	if _, err := f.service.RecordTerminalStates(f.ctx, "env_"+f.suffix, f.machine, false, []TerminalStateObservation{{ID: terminal, State: "running", Attention: "Claude: run it?"}}); err == nil {
		t.Fatal("the server took a program's words")
	}
}
