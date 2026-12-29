package recordingcontrol

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// sharedMachine is a machine of "owner" in Personal and shared into two teams that both record the owner; "dev" may open
// sessions through team-a alone, "both" through either, and team-b records "both".
func sharedMachine(t *testing.T) (wire.Policies, map[string]wire.Key) {
	t.Helper()
	keys := map[string]wire.Key{}
	policy := func(scope string, sessions, recorded, admins []string) wire.Policy {
		keys[scope] = newKey(t, scope, 1, nil).key
		return wire.Policy{Version: 1, Enabled: true, TeamID: scope, Keys: []wire.Key{keys[scope]}, TerminalAccounts: sessions, ExecAccounts: sessions, RecordAccounts: recorded,
			AdminAccounts: admins, ManualStart: wire.ManualStartAdmins, RetentionDays: 30, DiskQuotaMB: 64}
	}
	return policies(
		policy(wire.PersonalScope("owner"), nil, nil, []string{"owner"}),
		policy("team-a", []string{"owner", "dev", "both"}, []string{"owner"}, []string{"admin-a"}),
		policy("team-b", []string{"owner", "both"}, []string{"owner", "both"}, []string{"admin-b"}),
	), keys
}

func TestARunIsRecordedInTheWorkspaceItWasOpenedInAlone(t *testing.T) {
	held, keys := sharedMachine(t)
	controller, _ := testControllerWith(t, held, &fakeSessions{snapshots: map[string]session.Snapshot{}})
	signed := func(account, workspace string) Caller {
		return Caller{AccountID: account, Workspace: workspace, Signed: true}
	}
	asked := func(account, workspace string) Caller {
		return Caller{AccountID: account, Workspace: workspace, Exec: true}
	}
	for name, c := range map[string]struct {
		caller Caller
		manual bool
		want   string // the workspace recorded in, "" for none
		err    error
	}{
		"the owner in Personal":                       {caller: signed("owner", "personal")},
		"the owner in Personal, by hand":              {caller: signed("owner", "personal"), manual: true, want: wire.PersonalScope("owner")},
		"the owner in one team":                       {caller: signed("owner", "team-a"), want: "team-a"},
		"the owner in the other":                      {caller: signed("owner", "team-b"), want: "team-b"},
		"a team this machine is not in":               {caller: signed("owner", "team-c")},
		"a team this machine is not in, by hand":      {caller: signed("owner", "team-c"), manual: true, err: ErrPolicyPending},
		"an admin of a team in Personal":              {caller: signed("admin-a", "personal"), manual: true, err: ErrOwnerOnly},
		"the owner, naming nothing":                   {caller: asked("owner", "")},
		"the owner, naming nothing, by hand":          {caller: asked("owner", ""), manual: true, want: wire.PersonalScope("owner")},
		"the owner, asking for a team":                {caller: asked("owner", "team-b"), want: "team-b"},
		"the owner, asking for an unknown team":       {caller: asked("owner", "team-c"), err: ErrWorkspaceUnknown},
		"the same by hand":                            {caller: asked("owner", "team-c"), manual: true, err: ErrWorkspaceUnknown},
		"a member of one team, naming nothing":        {caller: asked("dev", ""), manual: true, err: ErrForbidden},
		"a member claiming the owner's Personal":      {caller: asked("dev", "personal"), err: ErrWorkspaceUnknown},
		"a member claiming a team that is not theirs": {caller: asked("dev", "team-b"), err: ErrWorkspaceUnknown},
		"a member of both, recorded in the one named": {caller: asked("both", "team-b"), want: "team-b"},
		"the same in the other":                       {caller: asked("both", "team-a")},
		"a recorded member who hides the team":        {caller: asked("both", ""), err: ErrWorkspaceUnknown},
		"a recorded member who invents one":           {caller: asked("both", "team-c"), err: ErrWorkspaceUnknown},
		"a stranger":                                  {caller: asked("stranger", "team-a"), err: ErrWorkspaceUnknown},
	} {
		request, err := controller.ExecRecording(c.caller, c.manual)
		if !errors.Is(err, c.err) || (request == nil) != (c.want == "") {
			t.Errorf("%s: %+v, %v", name, request, err)
			continue
		}
		if request != nil && (request.TeamID != c.want || !slices.Equal(request.Key.Public, keys[c.want].PublicKey)) {
			t.Errorf("%s: recorded in %q with its key %v", name, request.TeamID, slices.Equal(request.Key.Public, keys[c.want].PublicKey))
		}
	}
	if Code(ErrWorkspaceUnknown) != wire.ErrorWorkspaceUnknown || !wire.StartRefusal(wire.ErrorWorkspaceUnknown) {
		t.Error("the refusal has no code")
	}
}

// A team that gives someone only a terminal does not take their command, and the other way round.
func TestAWorkspaceIsAskedForTheActionItGives(t *testing.T) {
	held, _ := sharedMachine(t)
	held.Workspaces[1].TerminalAccounts, held.Workspaces[2].ExecAccounts = nil, nil // team-a: commands alone, team-b: terminals alone
	current := Policies{}
	for _, policy := range held.Workspaces {
		current = append(current, Policy{Policy: policy})
	}
	for _, c := range []struct {
		asked string
		exec  bool
		want  string
		err   error
	}{{"team-a", true, "team-a", nil}, {"team-b", true, "", ErrWorkspaceUnknown}, {"team-a", false, "", ErrWorkspaceUnknown}, {"team-b", false, "team-b", nil},
		{"", true, "team-a", nil}, {"", false, "team-b", nil}} {
		if got, err := current.workspace(Caller{AccountID: "both", Workspace: c.asked, Exec: c.exec}); got != c.want || !errors.Is(err, c.err) {
			t.Errorf("asked for %q, exec %v: %q %v, want %q %v", c.asked, c.exec, got, err, c.want, c.err)
		}
	}
}

func TestATeamsMachineHasOnlyThatTeam(t *testing.T) {
	controller, _ := testController(t, policyWith(1, newKey(t, "team_1", 1, nil).key), &fakeSessions{snapshots: map[string]session.Snapshot{}})
	for workspace, want := range map[string]error{"": nil, "team_1": nil, "personal": ErrWorkspaceUnknown, "team-x": ErrWorkspaceUnknown} {
		if request, err := controller.ExecRecording(Caller{AccountID: "watched", Workspace: workspace}, false); !errors.Is(err, want) || (want == nil) != (request != nil && request.TeamID == "team_1") {
			t.Errorf("%q: %+v, %v", workspace, request, err)
		}
	}
	// What the server signed as Personal, from before the team owned the machine, never becomes the team's.
	if request, err := controller.ExecRecording(Caller{AccountID: "watched", Workspace: "personal", Signed: true}, false); err != nil || request != nil {
		t.Errorf("a personal session: %+v, %v", request, err)
	}
}

func TestATerminalKeepsItsWorkspace(t *testing.T) {
	held, _ := sharedMachine(t)
	sessions := &fakeSessions{snapshots: map[string]session.Snapshot{"mine": running("owner"), "a": running("owner"), "unknown": running("owner")}}
	controller, _ := testControllerWith(t, held, sessions)
	attach := func(id, workspace string) bool {
		return controller.Attached(id, "", Caller{AccountID: "owner", Workspace: workspace, Signed: true})
	}
	if attach("mine", "personal") || !attach("a", "team-a") {
		t.Fatal("the team's rule records in the team alone")
	}
	if _, err := controller.StopRecording("a", "admin-b"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another team's admin stopped the recording: %v", err)
	}
	if _, err := controller.StopRecording("a", "admin-a"); err != nil {
		t.Fatal(err)
	}
	// Neither a resumed stream nor a restarted runtime loses the workspace, and policies start nothing in another one.
	reopened, err := New(controller.config)
	if err != nil {
		t.Fatal(err)
	}
	resumed := Caller{AccountID: "owner", Resumed: true}
	if reopened.Attached("mine", "", resumed) || reopened.Attached("unknown", "", resumed) || !reopened.Attached("a", "", resumed) {
		t.Fatal("a resumed terminal changed its workspace")
	}
	reopened.reconcile(reopened.config.Policies.Current())
	if sessions.snapshots["mine"].Recording != nil || sessions.snapshots["unknown"].Recording != nil || sessions.snapshots["a"].Recording == nil {
		t.Fatalf("the policies recorded another workspace's terminals: %+v", sessions.started)
	}
	// team-b leaves the machine: team-a's recording goes on; then team-a leaves, and it stops.
	got, _ := reopened.config.Policies.Replace(policies(held.Workspaces[:2]...))
	reopened.reconcile(got)
	if sessions.snapshots["a"].Recording == nil {
		t.Fatal("one team leaving stopped the other's recording")
	}
	got, _ = reopened.config.Policies.Replace(policies(held.Workspaces[:1]...))
	reopened.reconcile(got)
	if sessions.snapshots["a"].Recording != nil {
		t.Fatal("a team without the machine still records there")
	}
}

// One team's forged key stops that team's recordings alone.
func TestEachWorkspacePinsItsOwnKey(t *testing.T) {
	held, _ := sharedMachine(t)
	controller, _ := testControllerWith(t, held, &fakeSessions{})
	held.Workspaces = slices.Clone(held.Workspaces)
	held.Workspaces[1].Keys = []wire.Key{newKey(t, "team-a", 1, nil).key}
	got, err := controller.config.Policies.Replace(held)
	if !errors.Is(err, ErrKeyUnverified) || got.of("team-a").Usable() || !got.of("team-b").Usable() || !got.of(wire.PersonalScope("owner")).Usable() {
		t.Fatalf("%v: %+v", err, got)
	}
}

func TestOneWorkspacesBucketDoesNotHoldUpAnothers(t *testing.T) {
	held, _ := sharedMachine(t)
	sessions := &fakeSessions{metas: []recordings.Meta{{ID: "rec_a", TeamID: "team-a", Segments: 1}, {ID: "rec_b", TeamID: "team-b", Segments: 1}}}
	controller, _ := testControllerWith(t, held, sessions)
	controller.config.Archive = &fakeArchive{}
	controller.config.Now = func() time.Time { return time.Unix(1, 0) }
	controller.config.Put = func(_ context.Context, u teambucket.Authority, _ []byte) error {
		if u.URL == "https://bucket.example.test/rec_a/0" {
			return errors.New("bucket down")
		}
		return nil
	}
	controller.archive(t.Context())
	if controller.archivedCount("rec_a") != 0 || controller.archivedCount("rec_b") != 1 {
		t.Fatalf("a=%d b=%d", controller.archivedCount("rec_a"), controller.archivedCount("rec_b"))
	}
}
