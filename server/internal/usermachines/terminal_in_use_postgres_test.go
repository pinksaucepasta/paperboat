package usermachines

import (
	"slices"
	"testing"
	"time"
)

// Open terminals list over all pages: those somebody is in, then the other open ones, then those of a machine that is
// offline or not answering, each group by name. What the host last said holds only while it is current.
func TestOpenTerminalsInUseFirstPostgres(t *testing.T) {
	f := newWorkspaceMachineFixture(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.SQL().ExecContext(f.ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	away := "um_away_" + f.suffix
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,configured_capabilities,observed_capabilities)
VALUES($1,$2,$1,'linux','amd64','/workspace','online','occupied',false,ARRAY['terminal_host'],ARRAY['terminal_host'])`, away, f.account)
	t.Cleanup(func() {
		exec(`DELETE FROM paperboat.user_machine_terminal_sessions WHERE owner_account=$1`, f.account)
		exec(`DELETE FROM paperboat.user_machines WHERE id=$1`, away)
	})
	id := func(name string) string { return "iu_" + name + "_" + f.suffix }
	add := func(name, machine string) {
		exec(`INSERT INTO paperboat.user_machine_terminal_sessions(id,user_machine_id,owner_account,name) VALUES($1,$2,$3,$4)`, id(name), machine, f.account, name)
	}
	for _, name := range []string{"a", "b", "c", "d", "e", "silent"} {
		add(name, f.machine)
	}
	// Sorts before every other name; its host said somebody was in it, then went offline.
	add("0away", away)
	exec(`UPDATE paperboat.user_machine_terminal_sessions SET runtime_state='running',in_use=true,last_runtime_sync_at=now() WHERE id=$1`, id("0away"))
	report := func(inUse []string, ended ...string) {
		t.Helper()
		var states []TerminalStateObservation
		for _, name := range []string{"a", "b", "c", "d", "e"} {
			state := "running"
			if slices.Contains(ended, name) {
				state = "exited"
			}
			states = append(states, TerminalStateObservation{ID: id(name), State: state, InUse: slices.Contains(inUse, name)})
		}
		if _, err := f.service.RecordTerminalStates(f.ctx, "env_"+f.suffix, f.machine, false, states); err != nil {
			t.Fatal(err)
		}
	}
	// listed reads every page of two, and marks those reported in use with "*".
	listed := func() (names []string) {
		t.Helper()
		open := false
		for offset := 0; ; offset += 2 {
			page, total, err := f.service.TerminalSessionInventory(f.ctx, f.account, InventoryOptions{Limit: 2, Offset: offset, Closed: &open})
			if err != nil {
				t.Fatal(err)
			}
			for _, session := range page {
				if session.InUse {
					names = append(names, session.Name+"*")
				} else {
					names = append(names, session.Name)
				}
			}
			if offset+2 >= total {
				return names
			}
		}
	}
	expect := func(when string, want ...string) {
		t.Helper()
		if got := listed(); !slices.Equal(got, want) {
			t.Fatalf("%s: listed %v, want %v", when, got, want)
		}
	}
	report([]string{"b", "d", "e"})
	expect("somebody in b, d and e", "b*", "d*", "e*", "a", "c", "0away", "silent")

	// The same report again writes nothing.
	written := func() (at time.Time) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT updated_at FROM paperboat.user_machine_terminal_sessions WHERE id=$1`, id("b")).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := written()
	report([]string{"b", "d", "e"})
	if !written().Equal(before) {
		t.Fatal("an unchanged report wrote the session again")
	}

	// pb restarted: whoever was attached is gone, and one came back.
	report([]string{"c"})
	expect("after a restart", "c*", "a", "b", "d", "e", "0away", "silent")
	report([]string{"c"}, "c")
	expect("after c ended", "a", "b", "d", "e", "0away", "silent")
}
