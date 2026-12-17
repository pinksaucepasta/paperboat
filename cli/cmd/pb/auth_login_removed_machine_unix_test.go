//go:build darwin || linux

package main

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/selector"
)

// removedScenario is a signed-in computer whose daemon the server refuses (401): the real daemon, local API and
// login code run; only the machine setup steps (cleanup, install, pairing) are recorded. Wiping the setup (the fake
// install) makes the daemon accepted again, as a new pairing would.
type removedScenario struct {
	f             *loginDeviceFixture
	configPath    string
	profiles      config.ProfileStore
	url           string
	steps         *[]string
	refused       *atomic.Bool
	pairedAccount *string // LoginEnrollment.AccountID: the approval this process got confirms the owner (G-03, G-33)
	token         *string
	paired        *string // workspace the pairing enrollment was for
	// titles records every prompt login showed; a confirmed removal re-adds without one.
	titles *[]string
	ctx    context.Context // carries this scenario's login dependencies
}

func newRemovedScenario(t *testing.T, f *loginDeviceFixture) removedScenario {
	t.Helper()
	srv := loginDeviceServer(t, f)
	t.Setenv("HOME", t.TempDir()) // the replacement note lives in the user config directory
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	configPath, profiles := browserLoginFixture(t, srv.URL)
	root := commandRuntimeTestRoot(t)
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", filepath.Join(root, "identity"))
	state, err := runtimeIdentityStore()
	if err != nil {
		t.Fatal(err)
	}
	key := state.Current()
	if err = state.SaveRegistration(identity.Registration{ServerURL: srv.URL, MachineID: "machine_login", EnvironmentID: "machine_login", PublicKeyID: key.ID, PublicIdentityKey: base64.RawURLEncoding.EncodeToString(key.Public()), InboxPath: root, InstallationGeneration: 1, UpdatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	paths := localapi.Paths{StateRoot: root, RuntimeRoot: root, SocketPath: filepath.Join(root, "api.sock"), LockPath: filepath.Join(root, "daemon.lock")}
	var refused atomic.Bool
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- localdaemon.Run(ctx, localdaemon.DaemonConfig{Paths: paths, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), RefreshInterval: time.Hour, Source: loginInventorySource(func(context.Context) ([]api.UserMachine, error) {
			if refused.Load() {
				return nil, &api.APIError{Status: 401, Code: "unauthorized"}
			}
			return nil, nil
		})})
	}()
	steps := &[]string{}
	var token, paired, pairedAccount string
	t.Cleanup(func() {
		cancel()
		<-done
	})
	titles := &[]string{}
	rememberReplaced := func() (string, error) { *steps = append(*steps, "remember"); return "machine_login", nil }
	freshCleanup := func(*cobra.Command) error { // the real wipe also removes the sign-in
		*steps = append(*steps, "cleanup")
		return profiles.Delete(srv.URL)
	}
	runningSource := func() (string, installsource.Source, error) { return "/tmp/pb", installsource.Source{}, nil }
	installExecutable := func(context.Context, string, installsource.Source, string) (string, error) {
		*steps = append(*steps, "install")
		refused.Store(false)
		return "/tmp/pb", nil
	}
	authCtx := loginDeviceContext(t, srv, func(d *authDependencies) {
		d.chooseLoginAction = func(o selector.Options) (selector.Item, error) {
			*titles = append(*titles, o.Title)
			return selector.Item{}, selector.ErrCanceled
		}
		d.localMachineID = func(*config.Config) (string, error) {
			if len(*steps) > 0 {
				return "", nil // the setup was wiped
			}
			return "machine_login", nil
		}
		d.pairLoginDevice = func(_ *command.Context, _ string, e *config.LoginEnrollment) error {
			*steps = append(*steps, "pair")
			token, paired, pairedAccount = e.BootstrapToken, e.WorkspaceID, e.AccountID
			return nil
		}
	})
	waitForCommandSocket(t, paths.SocketPath)
	authCtx = withInstallDependencies(authCtx, func(d *installDependencies) {
		d.rememberReplaced, d.freshCleanup, d.runningSource, d.installExecutable = rememberReplaced, freshCleanup, runningSource, installExecutable
	})
	authCtx = withHostDependencies(authCtx, func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return paths, nil }
		d.isTerminal = func() bool { return true }
	})
	s := removedScenario{f: f, configPath: configPath, profiles: profiles, url: srv.URL, steps: steps, refused: &refused, token: &token, paired: &paired, pairedAccount: &pairedAccount, titles: titles, ctx: authCtx}
	// The first sign-in is the one the computer later loses; the daemon accepts it and the record is still there.
	f.kept = true
	if out, err := runBrowserLogin(t, s.ctx, configPath, "login", "--no-browser"); err != nil {
		t.Fatalf("first login: %v\n%s", err, out)
	}
	f.authorize, f.enrollCalls, f.kept, f.session = nil, 0, false, "cls_again" // a new approval is a new session
	refused.Store(true)
	return s
}

// The machine record was removed (the account lists no such machine): signing in again adds this computer back
// to the same account, once, with one approval, and says so.
func TestLoginAddsRemovedComputerBackToTheSameAccount(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{})
	// An older reset left a note naming another record; pairing would replace it, so the re-add must clear it.
	if err := bootstrap.SaveReplacement("machine_stale", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	out, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser", "--reauth")
	if err != nil {
		t.Fatalf("login --reauth: %v\n%s", err, out)
	}
	if *s.pairedAccount != "usr_browser" {
		t.Fatalf("re-add paired with account %q, want the one this login's own approval named", *s.pairedAccount)
	}
	if got := strings.Join(*s.steps, ","); got != "cleanup,install,pair" || *s.token != "readd-token" || s.f.enrollCalls != 1 {
		t.Fatalf("steps=%s token=%q enrollments=%d (the removed record must not be replaced, only cleaned and added)", got, *s.token, s.f.enrollCalls)
	}
	if strings.Count(out, "Code: ABCD-EFGH") != 1 || !strings.Contains(out, "This computer was removed from browser@example.test; adding it again.") || !strings.Contains(out, "Added") {
		t.Fatalf("one approval and the message expected:\n%s", out)
	}
	if left := bootstrap.LoadReplacement(time.Now()); left != "" {
		t.Fatalf("stale replacement note %q survived the re-add", left)
	}
	if len(*s.titles) != 0 {
		t.Fatalf("a removal the server confirmed needs no prompt: %v", *s.titles)
	}
	if profile, err := s.profiles.Load(s.url); err != nil || profile.Account.ID != "usr_browser" {
		t.Fatalf("sign-in not saved after the wipe: %v %+v", err, profile)
	}
}

// A machine that is still on the account is not re-added, whether personal or owned by a team (the personal
// machine list never shows team machines): the refusal keeps the --fresh advice and nothing is wiped. A lookup
// that fails without saying "no such machine" proves nothing and wipes nothing either.
func TestLoginDoesNotReaddAComputerThatIsStillOnTheAccount(t *testing.T) {
	for name, f := range map[string]*loginDeviceFixture{
		"personal":       {machines: []any{map[string]any{"id": "machine_login", "alias": "laptop"}}},
		"team-owned":     {machines: []any{map[string]any{"id": "machine_login", "alias": "laptop", "owner_team_id": "team_x"}}},
		"lookup failure": {lookupFail: 500},
		// A 404 is also what a live machine the account cannot see (left the team, no grant) answers.
		"invisible but alive": {invisible: true},
	} {
		t.Run(name, func(t *testing.T) { assertNotReadded(t, f) })
	}
}

func assertNotReadded(t *testing.T, f *loginDeviceFixture) {
	s := newRemovedScenario(t, f)
	out, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser", "--reauth")
	// The lookup ran and did not say "removed": nothing is wiped or enrolled; the daemon's refusal is what login reports.
	if err == nil || s.f.lookups == 0 || len(*s.steps) != 0 || s.f.enrollCalls != 0 {
		t.Fatalf("err=%v lookups=%d steps=%v enrollments=%d\n%s", err, s.f.lookups, *s.steps, s.f.enrollCalls, out)
	}
}

// An approval by another account is not a removal: that account does not list this computer, and login must not add it there.
func TestLoginReauthApprovedByAnotherAccountNeverReadds(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{})
	s.f.approvedBy = "other@example.test"
	out, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser", "--reauth")
	if err == nil || !strings.Contains(err.Error(), "approval came from other@example.test") || len(*s.steps) != 0 || s.f.enrollCalls != 0 {
		t.Fatalf("err=%v steps=%v enrollments=%d\n%s", err, *s.steps, s.f.enrollCalls, out)
	}
}

// The server refuses the new enrollment (plan limit): the refusal is shown, the sign-in is kept and nothing is wiped.
func TestLoginShowsTheServersRefusalToReaddARemovedComputer(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{enrollRefusal: "machine limit"})
	_, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser", "--reauth")
	if err == nil || !strings.Contains(err.Error(), "plan machine limit is reached") || len(*s.steps) != 0 {
		t.Fatalf("err=%v steps=%v", err, *s.steps)
	}
	if profile, err := s.profiles.Load(s.url); err != nil || profile.Account.ID != "usr_browser" {
		t.Fatalf("sign-in not kept: %v %+v", err, profile)
	}
}

// The server confirmed the removal, so a script or --json caller re-adds too (as `tailscale up` re-registers a node
// deleted in the admin panel): there is nothing working left to protect.
func TestLoginReaddsARemovedComputerWithoutATerminal(t *testing.T) {
	for name, args := range map[string][]string{"no terminal": nil, "json": {"--json"}} {
		t.Run(name, func(t *testing.T) {
			s := newRemovedScenario(t, &loginDeviceFixture{})
			s.ctx = withHostDependencies(s.ctx, func(d *hostDependencies) { d.isTerminal = func() bool { return false } })
			out, err := runBrowserLogin(t, s.ctx, s.configPath, append([]string{"login", "--no-browser", "--reauth"}, args...)...)
			if err != nil || strings.Join(*s.steps, ",") != "cleanup,install,pair" || s.f.enrollCalls != 1 {
				t.Fatalf("err=%v steps=%v enrollments=%d\n%s", err, *s.steps, s.f.enrollCalls, out)
			}
		})
	}
}

// Signed in, the service stopped (it cannot say it lost its enrollment) and no terminal: plain pb login, the
// command doctor names, still asks the server and re-adds. The wipe also removes the config naming the server, so
// the resumed sign-in must keep the server it was approved on.
func TestLoginReaddsARemovedComputerWhoseServiceIsStopped(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{})
	s.ctx = withHostDependencies(s.ctx, func(d *hostDependencies) { d.isTerminal = func() bool { return false } })
	s.ctx = withInstallDependencies(s.ctx, func(d *installDependencies) {
		wipe := d.freshCleanup
		d.freshCleanup = func(cmd *cobra.Command) error {
			cfg, err := config.Load(s.configPath)
			if err == nil {
				cfg.ServerURL = ""
				err = cfg.Save()
			}
			if err != nil {
				return err
			}
			return wipe(cmd)
		}
	})
	out, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser")
	if err != nil || strings.Join(*s.steps, ",") != "cleanup,install,pair" || *s.token != "readd-token" || s.f.enrollCalls != 1 {
		t.Fatalf("err=%v steps=%v token=%q enrollments=%d\n%s", err, *s.steps, *s.token, s.f.enrollCalls, out)
	}
}

// A machine paired with a token and then revoked: the daemon still answers the new sign-in (nothing refuses it), and
// the computer was not signed in before. pb login must still notice the server's removal and add it again.
func TestLoginReaddsARevokedComputerWhoseDaemonStillAnswers(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{})
	s.refused.Store(false)
	if err := s.profiles.Delete(s.url); err != nil {
		t.Fatal(err)
	}
	out, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser")
	if err != nil || strings.Join(*s.steps, ",") != "cleanup,install,pair" || *s.token != "readd-token" || s.f.enrollCalls != 1 {
		t.Fatalf("err=%v steps=%v token=%q enrollments=%d\n%s", err, *s.steps, *s.token, s.f.enrollCalls, out)
	}
	if !strings.Contains(out, "This computer was removed from browser@example.test; adding it again.") {
		t.Fatalf("message missing:\n%s", out)
	}
}

// The workspace the user named is carried into the re-enrollment; a team that refuses this account falls back to
// Personal with a line saying so.
func TestLoginReaddsToTheNamedWorkspaceOrFallsBackToPersonal(t *testing.T) {
	for name, c := range map[string]struct {
		forbid   bool
		wantWS   string
		wantAsks []string
		wantLine bool
	}{
		"team":      {false, "myteam", []string{"myteam"}, false},
		"forbidden": {true, "personal", []string{"myteam", "personal"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRemovedScenario(t, &loginDeviceFixture{forbidTeam: c.forbid})
			out, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser", "--reauth", "--workspace", "myteam")
			if err != nil {
				t.Fatalf("login: %v\n%s", err, out)
			}
			line := strings.Contains(out, "You can no longer add computers to myteam; adding this one to Personal instead.")
			if *s.paired != c.wantWS || strings.Join(s.f.enrollWorkspaces, ",") != strings.Join(c.wantAsks, ",") || line != c.wantLine {
				t.Fatalf("paired=%q asked=%v line=%v\n%s", *s.paired, s.f.enrollWorkspaces, line, out)
			}
		})
	}
}

// The old replacement note is cleared before anything is wiped: when it cannot be cleared the working setup is left
// untouched instead of stranded half-reset.
func TestLoginReaddStopsBeforeTheWipeWhenTheStaleNoteCannotBeCleared(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{})
	note, err := bootstrap.ReplacementPath()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(note, "blocker"), 0o700); err != nil { // removing a non-empty directory fails
		t.Fatal(err)
	}
	_, err = runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser", "--reauth")
	if err == nil || !strings.Contains(err.Error(), "replacement note") || len(*s.steps) != 0 {
		t.Fatalf("err=%v steps=%v", err, *s.steps)
	}
}

// pb login --api-token re-adds a computer the server removed, as a browser sign-in does (U5 open item 1).
func TestAPITokenLoginAddsRemovedComputerBack(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{})
	out, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--api-token", "pbat_"+strings.Repeat("a", 40))
	if err != nil {
		t.Fatalf("login --api-token: %v\n%s", err, out)
	}
	if got := strings.Join(*s.steps, ","); got != "cleanup,install,pair" || *s.token != "readd-token" || s.f.enrollCalls != 1 {
		t.Fatalf("steps=%s token=%q enrollments=%d", got, *s.token, s.f.enrollCalls)
	}
	if !strings.Contains(out, "This computer was removed from browser@example.test; adding it again.") || !strings.Contains(out, "with an API token") {
		t.Fatalf("output:\n%s", out)
	}
	if profile, err := s.profiles.Load(s.url); err != nil || profile.Account.ID != "usr_browser" {
		t.Fatalf("sign-in not saved after the wipe: %v %+v", err, profile)
	}
}

// Without a terminal or sudo the re-add cannot remove the old system service: the user-level part is wiped anyway,
// the sign-in finishes, and one line names the command that replaces the service (U5 open item 2).
func TestReaddWithoutAdministratorRightsStillSignsIn(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{})
	s.ctx = withInstallDependencies(s.ctx, func(d *installDependencies) {
		d.freshCleanup = func(*cobra.Command) error {
			*s.steps = append(*s.steps, "cleanup")
			return freshResetCleanupError{err: errors.Join(
				uninstallStepFailure{name: uninstallSystemRuntimeStep, err: &hostruntimecmd.AdministratorRequiredError{Step: "remove system Paperboat runtime", Reason: "no terminal can ask for a password"}},
				uninstallStepFailure{name: "remove user Paperboat state", err: errFreshResetStateRetained})}
		}
		d.purgeUserState = func(*cobra.Command, []string) error {
			*s.steps = append(*s.steps, "purge")
			return s.profiles.Delete(s.url)
		}
	})
	out, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser", "--reauth")
	if err != nil || strings.Contains(out, "reset was incomplete") {
		t.Fatalf("login: %v\n%s", err, out)
	}
	if got := strings.Join(*s.steps, ","); got != "cleanup,purge,install,pair" {
		t.Fatalf("steps=%s", got)
	}
	if strings.Count(out, "Run pb login again in a terminal where sudo can ask for your password") != 1 {
		t.Fatalf("the left service and its command were not named once:\n%s", out)
	}
	if profile, err := s.profiles.Load(s.url); err != nil || profile.Account.ID != "usr_browser" {
		t.Fatalf("sign-in not saved: %v %+v", err, profile)
	}
}

// A daemon that could not be stopped for another reason keeps the strict gate: it could restart and pick up the new
// sign-in, so nothing user-level is wiped and the re-add reports the incomplete reset.
func TestReaddKeepsTheGateForADaemonThatDidNotStop(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{})
	s.ctx = withInstallDependencies(s.ctx, func(d *installDependencies) {
		d.freshCleanup = func(*cobra.Command) error {
			*s.steps = append(*s.steps, "cleanup")
			return freshResetCleanupError{err: errors.Join(
				uninstallStepFailure{name: "stop local daemon", err: errors.New("service still running")},
				uninstallStepFailure{name: "remove user Paperboat state", err: errFreshResetStateRetained})}
		}
		d.purgeUserState = func(*cobra.Command, []string) error {
			t.Fatal("user state wiped while the daemon may still run")
			return nil
		}
	})
	if _, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser", "--reauth"); err == nil {
		t.Fatal("a re-add with a running daemon succeeded")
	}
}

// A sign-in by another account on a computer added to the previous one adds the computer again under the new account:
// the old record (still on the previous account) is never the new account's (user decision 12-07). A plain login on
// this signed-in computer is a no-op, so the switch is asked for with --change-account.
func TestLoginAdoptingAnotherAccountReaddsTheComputer(t *testing.T) {
	s := newRemovedScenario(t, &loginDeviceFixture{})
	s.f.kept = true // the old record still exists on the previous account
	s.f.approvedBy, s.f.session = "other@example.test", "cls_other"
	out, err := runBrowserLogin(t, s.ctx, s.configPath, "login", "--no-browser", "--change-account")
	if err != nil {
		t.Fatalf("login: %v\n%s", err, out)
	}
	if got := strings.Join(*s.steps, ","); got != "cleanup,install,pair" || s.f.enrollCalls != 1 {
		t.Fatalf("steps=%s enrollments=%d", got, s.f.enrollCalls)
	}
	if profile, err := s.profiles.Load(s.url); err != nil || profile.Account.ID != "usr_other" {
		t.Fatalf("approver's account not saved: %v %+v", err, profile)
	}
}
