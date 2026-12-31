package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

const teamSignInPage = "https://console.example.test/login/team/team-a"

// companyTeam is a server whose Team A needs a company sign-in, a person at a terminal who answers the question with
// yes, and what pb opened. listed runs before each answer to the workspace list, with its number.
type companyTeam struct {
	configPath, serverURL string
	signedIn, gone        atomic.Bool
	lists, asked          atomic.Int32
	opened                []string
	browserErr            error
	yes, terminal         bool
	wait                  time.Duration
	listed                func(n int32, w http.ResponseWriter) (answered bool)
}

func newCompanyTeam(t *testing.T) *companyTeam {
	t.Helper()
	team := &companyTeam{yes: true, terminal: true, wait: 10 * time.Second}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/client-configuration":
			writeAPIData(t, w, map[string]any{"version": "1", "machines_url": "https://console.example.test/machines", "console_url": "https://console.example.test"})
		case "/v1/workspaces":
			if n := team.lists.Add(1); team.listed != nil && team.listed(n, w) {
				return
			}
			items := []map[string]any{{"id": "personal", "name": "Personal", "kind": "personal", "role": "owner"}}
			if !team.gone.Load() {
				items = append(items, map[string]any{"id": "team-a", "name": "Team A", "kind": "team", "role": "member", "sso_required": true, "sso_signed_in": team.signedIn.Load()})
			}
			writeAPIData(t, w, map[string]any{"items": items})
		default:
			t.Errorf("unexpected request %s", r.URL.RequestURI())
		}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	team.configPath, team.serverURL = filepath.Join(dir, "config.json"), server.URL
	writeWorkspaceAuthProfile(t, dir, team.configPath, server.URL, "account-1")
	t.Setenv("PAPERBOAT_WORKSPACE", "")
	return team
}

func (c *companyTeam) context(ctx context.Context) context.Context {
	ctx = withHostDependencies(ctx, func(d *hostDependencies) {
		d.isTerminal = func() bool { return c.terminal }
		d.openBrowser = func(page string) error { c.opened = append(c.opened, page); return c.browserErr }
	})
	ctx = withHomeDependencies(ctx, func(d *homeDependencies) {
		d.confirm = func(prompt.ConfirmOptions) (bool, error) { c.asked.Add(1); return c.yes, nil }
	})
	return withTimings(ctx, func(timings *commandTimings) {
		timings.companySignInWait, timings.companySignInPoll = c.wait, 5*time.Millisecond
	})
}

func (c *companyTeam) run(ctx context.Context, args ...string) (int, string) {
	var output bytes.Buffer
	code := run(c.context(ctx), append([]string{"--config", c.configPath}, args...), &output, &output)
	return code, output.String()
}

func (c *companyTeam) saved(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load(c.configPath)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := loadWorkspaceDefault(cfg, c.serverURL, "account-1")
	if err != nil {
		t.Fatal(err)
	}
	return selected
}

// The sign-in may be done here or on any other device: pb only asks the server.
func TestSwitchSignsInAtTheCompanyAndGoesOn(t *testing.T) {
	team := newCompanyTeam(t)
	team.listed = func(n int32, w http.ResponseWriter) bool {
		switch {
		case n == 4: // a server in trouble does not end the wait
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		case n == 5: // nor a lost connection
			panic(http.ErrAbortHandler)
		case n > 6:
			team.signedIn.Store(true)
		}
		return false
	}
	code, output := team.run(t.Context(), "switch", "team-a")
	if code != 0 || team.saved(t) != "team-a" || len(team.opened) != 1 || team.opened[0] != teamSignInPage || team.asked.Load() != 1 {
		t.Fatalf("exit %d, saved %q, opened %v, asked %d\n%s", code, team.saved(t), team.opened, team.asked.Load(), output)
	}
	for _, want := range []string{teamSignInPage, "Waiting for your company sign-in", "Switched active workspace to Team A"} {
		if !strings.Contains(output, want) {
			t.Errorf("output lacks %q:\n%s", want, output)
		}
	}
	// The workspace in use asks too once its sign-in has run out.
	team.signedIn.Store(false)
	team.lists.Store(0)
	if code, output := team.run(t.Context(), "switch", "team-a"); code != 0 || team.asked.Load() != 2 {
		t.Fatalf("exit %d, asked %d\n%s", code, team.asked.Load(), output)
	}
}

func TestSwitchListMarksTheTeamThatNeedsCompanySignIn(t *testing.T) {
	team := newCompanyTeam(t)
	var described string
	ctx := withWorkspaceDependencies(t.Context(), func(d *workspaceDependencies) {
		d.choose = func(options selector.Options) (selector.Item, error) {
			described = options.Items[1].Description
			team.signedIn.Store(true) // done in the browser before the question was answered
			return options.Items[1], nil
		}
	})
	if code, output := team.run(ctx, "switch"); code != 0 || team.saved(t) != "team-a" || len(team.opened) != 0 {
		t.Fatalf("exit %d, saved %q, opened %v\n%s", code, team.saved(t), team.opened, output)
	}
	if described != "team · member · needs company sign-in" {
		t.Fatalf("the row says %q", described)
	}
}

func TestSwitchWithoutABrowserShowsTheLink(t *testing.T) {
	team := newCompanyTeam(t)
	team.browserErr = errors.New("no browser")
	team.listed = func(n int32, _ http.ResponseWriter) bool { team.signedIn.Store(n > 3); return false }
	if code, output := team.run(t.Context(), "switch", "team-a"); code != 0 || !strings.Contains(output, teamSignInPage) || !strings.Contains(output, "Could not open a browser. Use the link above.") {
		t.Fatalf("exit %d\n%s", code, output)
	}
}

func TestScriptsNeverWaitForACompanySignIn(t *testing.T) {
	team := newCompanyTeam(t)
	team.terminal = false
	code, output := team.run(t.Context(), "switch", "team-a")
	if code == 0 || team.saved(t) != "" || len(team.opened) != 0 || team.asked.Load() != 0 || team.lists.Load() != 1 {
		t.Fatalf("exit %d, saved %q, opened %v, asked %d, %d lists\n%s", code, team.saved(t), team.opened, team.asked.Load(), team.lists.Load(), output)
	}
	if !strings.Contains(output, "Team team-a needs company sign-in. Run `pb switch team-a` in a terminal to sign in.") {
		t.Fatalf("output lacks the command:\n%s", output)
	}
	// Every other command with --json names it too.
	refused := &api.APIError{Status: http.StatusForbidden, Code: api.TeamSSORequiredCode, Details: map[string]any{"team_id": "acme"}}
	const want = "Your company sign-in for acme has run out. Run `pb switch acme` to sign in again."
	if failure := classifyCLIJSONError(refused); failure.Code != api.TeamSSORequiredCode || failure.Message != want || failure.Recovery != want || failure.StateChanged != false {
		t.Fatalf("json failure %+v", failure)
	}
}

// The person behind an API token approves it in the console; a sign-in here would change nothing.
func TestAnAPITokenIsNotAskedToSignInAtTheCompany(t *testing.T) {
	team := newCompanyTeam(t)
	dir := filepath.Join(filepath.Dir(team.configPath), "credentials")
	store := config.ProfileStore{Path: dir, Secrets: config.FileSecretStore{Dir: filepath.Join(dir, "secrets")}}
	profile, err := store.Load(team.serverURL)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := store.CredentialFor(team.serverURL)
	if err != nil {
		t.Fatal(err)
	}
	profile.ServerAuthorized = true
	if err := store.Replace(profile, credential); err != nil {
		t.Fatal(err)
	}
	code, output := team.run(t.Context(), "switch", "team-a")
	if code == 0 || team.saved(t) != "" || len(team.opened) != 0 || team.asked.Load() != 0 || !strings.Contains(output, api.PublicMessage(api.TeamApprovalRequiredCode)) {
		t.Fatalf("exit %d, saved %q, opened %v, asked %d\n%s", code, team.saved(t), team.opened, team.asked.Load(), output)
	}
}

func TestACompanySignInThatDoesNotHappenKeepsTheWorkspace(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*companyTeam, context.CancelFunc)
		says   string
	}{
		"declined":       {func(c *companyTeam, _ context.CancelFunc) { c.yes = false }, ""},
		"closed browser": {func(c *companyTeam, _ context.CancelFunc) { c.wait = 50 * time.Millisecond }, "You did not finish the company sign-in for team-a in time."},
		"Ctrl C": {func(c *companyTeam, cancel context.CancelFunc) {
			c.listed = func(n int32, _ http.ResponseWriter) bool {
				if n == 4 {
					cancel()
				}
				return false
			}
		}, ""},
		"removed from the team": {func(c *companyTeam, _ context.CancelFunc) {
			c.listed = func(n int32, _ http.ResponseWriter) bool { c.gone.Store(n > 3); return false }
		}, "You are not a member of team-a any more."},
		"this login ended": {func(c *companyTeam, _ context.CancelFunc) {
			c.listed = func(n int32, w http.ResponseWriter) bool {
				if n > 3 {
					w.WriteHeader(http.StatusUnauthorized)
				}
				return n > 3
			}
		}, "Your Paperboat session is no longer valid. Run `pb login`"},
	} {
		t.Run(name, func(t *testing.T) {
			team := newCompanyTeam(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tc.change(team, cancel)
			code, output := team.run(ctx, "switch", "team-a")
			if (code == 0) != (name == "declined") || team.saved(t) != "" || !strings.Contains(output, tc.says) {
				t.Fatalf("exit %d, saved %q\n%s", code, team.saved(t), output)
			}
		})
	}
}

type endedLogin struct{ config.AuthSource }

func (endedLogin) Credential() (config.Credential, error) {
	return config.Credential{}, &sessionauth.SignedOutError{Cause: &api.APIError{Status: http.StatusBadRequest, Code: "invalid_grant"}}
}

// The wait also ends when it is the renewal that hears of it.
func TestTheWaitForACompanySignInEndsWithTheLogin(t *testing.T) {
	client := api.New("https://api.example.test", config.Credential{}, nil)
	client.SetCredentialSource(endedLogin{})
	if err := awaitCompanySignIn(newCompanyTeam(t).context(t.Context()), client, "team-a"); !errors.Is(err, api.ErrUnauthenticated) {
		t.Fatalf("the wait ended with %v", err)
	}
}
