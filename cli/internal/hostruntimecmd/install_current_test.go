package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// serviceAnswers makes paperboatd's status report server as the installation's (an error: the service is down).
func serviceAnswers(t *testing.T, server string, err error) {
	t.Helper()
	old := adminCall
	t.Cleanup(func() { adminCall = old })
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		result, _ := json.Marshal(adminapi.Status{Version: "1", ControlURL: server})
		return adminapi.Response{OK: true, Result: result}, err
	}
}

// Another server always installs; otherwise the caller's check decides. The installed server is paperboatd's.
func TestAlreadyCurrent(t *testing.T) {
	asked := 0
	ctx := WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { asked++; return true })
	const server = "https://api.example.test"
	serviceAnswers(t, server+"/", nil)
	if !alreadyCurrent(ctx, installsource.Source{}, "") || !alreadyCurrent(ctx, installsource.Source{}, server) {
		t.Fatal("the active build with no or the same server is not current")
	}
	for name, current := range map[string]bool{
		"another server": alreadyCurrent(ctx, installsource.Source{}, "https://other.example.test"),
		"no check":       alreadyCurrent(context.Background(), installsource.Source{}, ""),
	} {
		if current {
			t.Errorf("%s: counted as current", name)
		}
	}
	serviceAnswers(t, "", errors.New("no socket"))
	if alreadyCurrent(ctx, installsource.Source{}, server) {
		t.Error("a selected server counted as the installation's while paperboatd does not answer")
	}
	if asked != 2 {
		t.Fatalf("check asked %d times, want 2", asked)
	}
}

// pb install with a menu bar choice the computer does not match (the app placed but turned off, or missing but on)
// installs again, so the record changes and paperboatd places or removes the app. Where no app can show, the choice
// changes nothing.
func TestAlreadyCurrentCountsTheMenuBarChoice(t *testing.T) {
	serviceAnswers(t, "", nil)
	possible, placed := true, true
	oldPossible, oldPlaced := trayPossible, trayPlaced
	t.Cleanup(func() { trayPossible, trayPlaced = oldPossible, oldPlaced })
	trayPossible, trayPlaced = func() bool { return possible }, func() bool { return placed }
	ctx := WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { return true })
	for _, test := range []struct {
		possible, placed, chosen, off, current bool
	}{
		{true, true, false, false, true},  // pb login, pb pair: no choice
		{true, false, false, false, true}, // no choice keeps whatever is there
		{true, true, true, false, true},   // on and placed
		{true, false, true, true, true},   // off and absent
		{true, true, true, true, false},   // turned off: remove
		{true, false, true, false, false}, // turned back on: place
		{false, false, true, false, true}, // headless: nothing to place
	} {
		possible, placed = test.possible, test.placed
		run := ctx
		if test.chosen {
			run = WithMenuBarChoice(ctx, test.off)
		}
		if got := alreadyCurrent(run, installsource.Source{}, ""); got != test.current {
			t.Errorf("%+v: current %v", test, got)
		}
	}
}
