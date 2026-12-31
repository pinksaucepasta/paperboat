package rootupdate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/shared/clientupdate"
	"github.com/pinksaucepasta/paperboat/shared/releaseindex"
)

const newestVersion = "2026.12.11.1"

func (h *harness) names(policy clientupdate.Policy) {
	h.deps.AskServer = func(context.Context, string) (clientupdate.Policy, error) { return policy, nil }
}

func (h *harness) untouched() {
	h.t.Helper()
	if h.read(h.binary) != "old binary" || exists(updatePath(pendingName)) || h.source.fetches() != 0 {
		h.t.Fatal("the installed pb was touched")
	}
}

func outcomeOf(t *testing.T, raw json.RawMessage, err error) Outcome {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var outcome Outcome
	if err := json.Unmarshal(raw, &outcome); err != nil {
		t.Fatal(err)
	}
	return outcome
}

func stateOf(t *testing.T, u *Updater) Status {
	t.Helper()
	raw, err := u.State()
	if err != nil {
		t.Fatal(err)
	}
	var state Status
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestNothingGoesDownByItself(t *testing.T) {
	h := setup(t, newestVersion)
	automaticReady(t, newestVersion)
	updater := New(h.deps)
	if result, err := updater.automaticCheck(context.Background()); err != nil || result.Updated {
		t.Fatalf("automatic: %+v, %v", result, err)
	}
	if state := stateOf(t, updater); state.State != "newer" || state.ServerVersion != newVersion {
		t.Fatalf("state = %+v", state)
	}
	raw, err := updater.Now(context.Background())
	if outcome := outcomeOf(t, raw, err); outcome.Result != "newer" || outcome.To != newVersion {
		t.Fatalf("pb update: %+v", outcome)
	}
	h.untouched()
}

func TestGoingDownNeedsAYesToTheVersionTheServerNamesNow(t *testing.T) {
	h := setup(t, newestVersion)
	h.source.release.DataFormat = releaseindex.DataFormat
	updater := New(h.deps)
	raw, err := updater.ToServer(context.Background(), "")
	if outcome := outcomeOf(t, raw, err); outcome.Result != "older" || outcome.To != newVersion {
		t.Fatalf("without a yes: %+v", outcome)
	}
	if _, err := updater.ToServer(context.Background(), oldVersion); err == nil || !strings.Contains(err.Error(), newVersion) {
		t.Fatalf("a yes to another version: %v", err)
	}
	h.untouched()
	raw, err = updater.ToServer(context.Background(), newVersion)
	if outcome := outcomeOf(t, raw, err); outcome.Result != "restarting" || h.read(h.binary) != "new binary bytes" || h.read(PreviousBinary()) != "old binary" {
		t.Fatalf("agreed: %+v", outcome)
	}
	h.waitExit()
}

func TestGoingDownIsRefused(t *testing.T) {
	for name, change := range map[string]func(*harness){
		"another data format":                    func(h *harness) { h.source.release.DataFormat = releaseindex.DataFormat + 1 },
		"a format the signed file does not name": func(h *harness) { h.source.release.DataFormat = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			h := setup(t, newestVersion)
			change(h)
			raw, err := New(h.deps).ToServer(context.Background(), newVersion)
			if outcome := outcomeOf(t, raw, err); outcome.Result != "add_again" {
				t.Fatalf("outcome = %+v", outcome)
			}
			h.untouched()
		})
	}
	t.Run("the server does not answer", func(t *testing.T) {
		h := setup(t, newestVersion)
		h.source.release.DataFormat = releaseindex.DataFormat
		updater := New(h.deps)
		if _, err := updater.askServer(context.Background()); err != nil {
			t.Fatal(err)
		}
		updater.deps.AskServer = func(context.Context, string) (clientupdate.Policy, error) {
			return clientupdate.Policy{}, errors.New("offline")
		}
		if _, err := updater.ToServer(context.Background(), newVersion); err == nil {
			t.Fatal("went down on a kept word")
		}
		h.untouched()
	})
}

func TestJoinTakesTheNamedVersionAndNeverGoesDown(t *testing.T) {
	for _, from := range []string{oldVersion, newestVersion} {
		h := setup(t, from)
		h.source.release.DataFormat = releaseindex.DataFormat
		h.deps.Server = func() string { return "" }
		// Signed out or with a host child that does not answer, the updater sees no machine: neither means "belongs nowhere".
		h.deps.MachineID = func(context.Context) (string, error) { return "", nil }
		h.deps.Belongs = func(context.Context) (bool, error) { return true, nil }
		if _, err := New(h.deps).Join(context.Background(), newVersion); !errors.Is(err, ErrBelongsToServer) {
			t.Fatalf("a computer that belongs to a server: %v", err)
		}
		h.deps.Belongs = func(context.Context) (bool, error) { return false, errors.New("the host child is not ready") }
		if _, err := New(h.deps).Join(context.Background(), newVersion); !errors.Is(err, ErrBelongingUnknown) {
			t.Fatalf("a host child that does not answer: %v", err)
		}
		h.untouched()
		h.deps.Belongs = func(context.Context) (bool, error) { return false, nil }
		if _, err := New(h.deps).Join(context.Background(), "dev-1234"); !errors.Is(err, ErrInvalidRelease) {
			t.Fatalf("not a release: %v", err)
		}
		h.untouched()
		raw, err := New(h.deps).Join(context.Background(), newVersion)
		if from == newestVersion {
			if outcome := outcomeOf(t, raw, err); outcome.Result != "newer" {
				t.Fatalf("a newer pb: %+v", outcome)
			}
			h.untouched()
			continue
		}
		if outcome := outcomeOf(t, raw, err); outcome.Result != "restarting" || h.read(h.binary) != "new binary bytes" {
			t.Fatalf("from %s: %+v", from, outcome)
		}
		h.waitExit()
	}
}

// The signed list may answer with another version than the one asked for only by a defect; it is never installed.
func TestASourceThatAnswersWithAnotherVersionIsRefused(t *testing.T) {
	h := setup(t, oldVersion)
	h.names(clientupdate.Policy{ServerVersion: newestVersion})
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrInvalidRelease) {
		t.Fatalf("err = %v", err)
	}
	h.untouched()
}

func TestAVersionThatCannotBeInstalledIsNamed(t *testing.T) {
	for reason, err := range map[string]error{
		"withdrawn": withdrawnVersion(newVersion),
		"unknown":   unavailableVersion(newVersion, bootstrap.ErrVersionUnknown),
	} {
		h := setup(t, oldVersion)
		automaticReady(t, oldVersion)
		h.source.err = err
		updater := New(h.deps)
		if result, checkErr := updater.automaticCheck(context.Background()); checkErr != nil || result.Updated {
			t.Fatalf("%s: %+v, %v", reason, result, checkErr)
		}
		if state := stateOf(t, updater); state.State != reason {
			t.Fatalf("%s: state = %q", reason, state.State)
		}
		h.untouched()
	}
}

func TestBelowTheMinimum(t *testing.T) {
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	for _, test := range []struct {
		name    string
		enforce *time.Time
		busy    bool
		updated bool
	}{
		{"before the date, idle", &future, false, true},
		{"before the date, busy", &future, true, false},
		{"after the date, busy", &past, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := setup(t, oldVersion)
			// Automatic updates off and no window: neither holds a forced update.
			if err := saveSettings(autoupdate.DefaultPreferences(false)); err != nil {
				t.Fatal(err)
			}
			h.names(clientupdate.Policy{ServerVersion: newVersion, MinimumVersion: newVersion, EnforceAt: test.enforce})
			h.deps.Busy = func(context.Context) (bool, string, error) { return test.busy, "ssh stream", nil }
			updater := New(h.deps)
			result, err := updater.automaticCheck(context.Background())
			if err != nil || result.Updated != test.updated {
				t.Fatalf("result %+v, %v", result, err)
			}
			if test.updated {
				h.waitExit()
				return
			}
			h.untouched()
			if state := stateOf(t, updater); state.State != "held" || state.Held != "ssh stream" {
				t.Fatalf("state = %+v", state)
			}
		})
	}
}

func TestADevelopmentBuildIsNeverForced(t *testing.T) {
	word := serverWord{Minimum: newVersion}
	if below, overdue := word.below("dev-1234", time.Now()); below || overdue {
		t.Fatal("a build of one's own was forced")
	}
}

func TestTheServersLastWordStaysValidForThatServerOnly(t *testing.T) {
	h := setup(t, oldVersion)
	silent := func(context.Context, string) (clientupdate.Policy, error) {
		return clientupdate.Policy{}, errors.New("offline")
	}
	h.deps.AskServer, h.source.found = silent, true
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, ErrServerSilent) {
		t.Fatalf("a server that never spoke: %v", err)
	}
	h.names(clientupdate.Policy{ServerVersion: newVersion})
	if _, err := New(h.deps).askServer(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.deps.AskServer = silent
	same := h.deps
	same.Version = newVersion
	raw, err := New(same).Now(context.Background())
	if outcome := outcomeOf(t, raw, err); outcome.Result != "up_to_date" || !outcome.ServerSilent || outcome.To != newVersion {
		t.Fatalf("already on its last word: %+v", outcome)
	}
	other := h.deps
	other.Server = func() string { return "https://other.example.test" }
	if _, err := New(other).Now(context.Background()); !errors.Is(err, ErrServerSilent) {
		t.Fatalf("another server's word counted: %v", err)
	}
	h.untouched()
	raw, err = New(h.deps).Now(context.Background()) // an update already due still runs: the files come from us
	if outcome := outcomeOf(t, raw, err); outcome.Result != "restarting" {
		t.Fatalf("outcome = %+v", outcome)
	}
	h.waitExit()
}

func TestAServerThatNamesNoVersion(t *testing.T) {
	h := setup(t, oldVersion)
	h.names(clientupdate.Policy{})
	raw, err := New(h.deps).Now(context.Background())
	if outcome := outcomeOf(t, raw, err); outcome.Result != "no_version" {
		t.Fatalf("outcome = %+v", outcome)
	}
	h.untouched()
}

// Also after the date a host that refuses or is unhealthy stops the update.
func TestOverdueStillAsksTheRunningVersion(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	for name, test := range map[string]struct {
		gate    *fakeGate
		updated bool
	}{
		"accepted":  {&fakeGate{}, true},
		"refused":   {&fakeGate{refuse: hostdproto.UpdateGateDrain}, false},
		"unhealthy": {&fakeGate{refuse: hostdproto.UpdateGateCandidate}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := setup(t, oldVersion)
			h.names(clientupdate.Policy{ServerVersion: newVersion, MinimumVersion: newVersion, EnforceAt: &past})
			h.deps.Gate = test.gate.call
			result, err := New(h.deps).automaticCheck(context.Background())
			if result.Updated != test.updated || (err == nil) != test.updated {
				t.Fatalf("result %+v, %v", result, err)
			}
			if test.updated {
				h.waitExit()
			} else if h.read(h.binary) != "old binary" || exists(updatePath(pendingName)) {
				t.Fatal("the installed pb was touched")
			}
		})
	}
}
