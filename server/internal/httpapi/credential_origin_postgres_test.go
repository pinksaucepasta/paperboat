package httpapi

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/browserterminal"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/recordings"
	"github.com/pinksaucepasta/paperboat/server/internal/testauth"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// makesCredential are the functions that make a pb session, or the pairing one comes from.
var makesCredential = []string{"CreateClientSessionTx", "CreateClientSession", "IssueClientTokensTx", "persistInstallationCLISessionTx",
	"CreateUserMachinePairing", "CreateBootstrapPairing", "RetryBootstrapPairing", "CreateAuthenticatedMachineInstallationPairing"}

const (
	byPerson          = "person"
	byToken           = "team token"
	bySession         = "session of a team token"
	byPersonalSession = "session of a personal token"
	byRecipe          = "recipe"
)

// credentialWays are all ways from one credential to a pb session. from are the callers of makesCredential that a way runs;
// refused are the origins that do not have it.
var credentialWays = []struct {
	name    string
	from    []string
	refused []string
	get     func(credentialWorld, credentialOrigin) sessionMaterial
}{
	{"install command or pairing link", []string{"StartEnrollmentWithOptions", "CreatePairing", "provisionApprovedUserMachineWithOperation", "persistInstallationCLISessionTx", "CreateClientSessionTx"}, []string{byRecipe},
		func(w credentialWorld, o credentialOrigin) sessionMaterial {
			return w.install(w.pair(w.enroll(o.bearer)))
		}},
	{"install command opened again", []string{"RetryEnrollment"}, []string{byRecipe},
		func(w credentialWorld, o credentialOrigin) sessionMaterial {
			id, _ := w.enroll(o.bearer)
			if id == "" {
				return sessionMaterial{}
			}
			w.must(http.MethodPost, "/v1/machine-enrollments/"+id+"/cancel", o.bearer, `{}`)
			return w.install(w.pair(w.link(http.MethodPost, "/v1/machine-enrollments/"+id+"/retry", o.bearer)))
		}},
	{"installation fetched again after it expired", []string{"provisionRecoveredUserMachine"}, []string{byRecipe},
		func(w credentialWorld, o credentialOrigin) sessionMaterial {
			verifier, key := w.pair(w.enroll(o.bearer))
			if w.install(verifier, key).AccessToken == "" {
				return sessionMaterial{}
			}
			w.f.exec(w.t, `UPDATE user_machine_pairings SET expires_at=now()-interval '1 second' WHERE public_identity_key=$1`, key)
			return w.install(verifier, key)
		}},
	{"installation made again after it was lost", []string{"provisionRecoveredUserMachine"}, []string{byRecipe},
		func(w credentialWorld, o credentialOrigin) sessionMaterial {
			verifier, key := w.pair(w.enroll(o.bearer))
			if w.install(verifier, key).AccessToken == "" {
				return sessionMaterial{}
			}
			w.f.exec(w.t, `UPDATE user_machine_pairings SET expires_at=now()-interval '1 second',installation_config_ciphertext=NULL WHERE public_identity_key=$1`, key)
			return w.install(verifier, key)
		}},
	{"setup inside a session", []string{"PrepareAuthenticatedMachineInstallation"}, []string{byToken},
		func(w credentialWorld, o credentialOrigin) sessionMaterial {
			key, verifier := newMachineKey(w.t), "verifier-"+uuid.NewString()
			status, _, body := w.f.do(w.t, http.MethodPost, "/v1/machines/setup", o.bearer, `{"alias":"setup","platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"`+key+`","runtime_versions":{"pb":"test"}}`)
			if o.kind == byToken && status == http.StatusUnauthorized {
				return sessionMaterial{} // the token itself is no session
			}
			var id, generation string
			if err := w.f.store.SQL().QueryRowContext(w.t.Context(), `SELECT id,installation_generation FROM user_machines WHERE public_identity_key=$1`, key).Scan(&id, &generation); err != nil {
				w.t.Fatalf("setup = %s: %v", body, err)
			}
			status, code, _ := w.f.do(w.t, http.MethodPost, "/v1/machines/"+id+"/machine-installations", o.bearer, `{"verifier":"`+verifier+`","public_identity_key":"`+key+`","installation_generation":`+generation+`}`)
			if status >= 300 {
				w.t.Fatalf("installation in a session = %d %s", status, code)
			}
			return w.install(verifier, key)
		}},
	{"session refresh", []string{"Refresh"}, []string{byToken},
		func(w credentialWorld, o credentialOrigin) sessionMaterial {
			if o.refresh == "" {
				return sessionMaterial{}
			}
			out := refreshDevice(w.t, w.f.handler, o.refresh, http.StatusOK)
			return sessionMaterial{AccessToken: out.AccessToken, RefreshToken: out.RefreshToken, ServerAuthorized: true}
		}},
	{"session from an API token", []string{"StartAPITokenSession"}, []string{byPerson, bySession, byPersonalSession, byRecipe},
		func(w credentialWorld, o credentialOrigin) sessionMaterial {
			_, _, body := w.f.do(w.t, http.MethodPost, "/v1/auth/api-token-sessions", o.bearer, `{"client_label":"ci","device_type":"server","os":"linux"}`)
			out := tokensOf(body)
			return sessionMaterial{AccessToken: out.AccessToken, RefreshToken: out.RefreshToken, ServerAuthorized: true}
		}},
	// The person's own, and the recipe link, are how credentialWorld.origin makes those two: a session that is not bound to
	// its recipe fails every row above.
	{"pairing code, QR code or app sign-in", []string{"pollGrant"}, []string{byPerson, byToken, bySession, byPersonalSession, byRecipe}, // the console alone
		func(w credentialWorld, o credentialOrigin) sessionMaterial {
			grant := authorizeDevice(w.t, w.f.handler)
			if status, code, _ := w.f.do(w.t, http.MethodPost, "/v1/auth/device/requests/"+grant.UserCode+"/approve", o.bearer, `{}`); status < 400 || status >= 500 {
				w.t.Errorf("%s approves a sign-in = %d %s", o.kind, status, code)
			}
			pollDevice(w.t, w.f.handler, grant.DeviceCode, http.StatusBadRequest)
			return sessionMaterial{}
		}},
	{"recipe link", []string{"StartRecipeSession"}, []string{byPerson, byToken, bySession, byPersonalSession, byRecipe},
		func(w credentialWorld, o credentialOrigin) sessionMaterial {
			_, _, body := w.f.do(w.t, http.MethodPost, "/v1/auth/recipe-sessions", o.bearer, `{"token_id":"unknown000","auth":"","client_label":"ci","device_type":"server","os":"linux"}`)
			return sessionMaterial{AccessToken: tokensOf(body).AccessToken}
		}},
}

// lastingCredentials are what outlives the credential that makes it, so only a person makes one.
var lastingCredentials = map[string]struct{ path, body string }{
	"recording link": {"/v1/recordings/RECORDING/share", `{}`},
	"access key":     {"/v1/tunnels/TUNNEL/access-keys", `{"name":"key"}`},
	"hosted agent":   {"/v1/teams/TEAM/agents/agent/approve", `{}`},
	"API token":      {"/v1/workspaces/TEAM/api-tokens", `{"name":"made"}`},
	"recipe":         {"/v1/workspaces/TEAM/recipes", `{}`},
}

// credentialTables hold a secret that lets somebody in, and what may put one there.
var credentialTables = map[string]string{
	"cli_access_tokens":             "credentialWays",
	"cli_refresh_tokens":            "credentialWays",
	"client_refresh_redemptions":    "credentialWays: session refresh",
	"user_machine_pairings":         "credentialWays",
	"access_keys":                   "lastingCredentials",
	"agent_tokens":                  "lastingCredentials: hosted agent",
	"api_tokens":                    "lastingCredentials",
	"recipes":                       "lastingCredentials",
	"sessions":                      "signing in to the console",
	"pending_sign_ins":              "signing in to the console",
	"sign_in_links":                 "signing in to the console",
	"github_app_setups":             "a console session alone",
	"browser_access_sessions":       "a console session alone, for one address; ends with it",
	"browser_terminal_tickets":      "a console session's, a person's pb sign-in's or a guest's, for one terminal, seconds",
	"terminal_guest_sessions":       "the code of one shared terminal",
	"inspector_credentials":         "any origin that may inspect the tunnel: that tunnel alone, at most five minutes, also after the origin ended",
	"selfhost_join_tokens":          "a console session alone",
	"team_scim_tokens":              "a signed-in person alone (tokenNever, recipeRoute)",
	"team_setup_links":              "a signed-in person alone (tokenNever, recipeRoute)",
	"team_setup_sessions":           "a setup link: one team's sign-in settings alone",
	"operator_sessions":             "the operators' own sign-in",
	"operator_invitations":          "the operators' own sign-in",
	"breakglass_runs":               "the operators' own sign-in",
	"recording_shares":              "lastingCredentials: recording link",
	"device_grants":                 "credentialWays: pairing code; the console alone approves one",
	"agent_consents":                "the console alone approves one",
	"terminal_code_access":          "a console session alone",
	"selfhost_share_codes":          "a console session alone",
	"installation_join_codes":       "the operators' own sign-in",
	"operator_recovery_codes":       "the operators' own sign-in",
	"user_recovery_codes":           "signing in to the console",
	"control_helper_enrollments":    "credentialWays: the computer's own identity, never its person's",
	"control_connector_generations": "the computer's own identity, never its person's",
	"browser_machine_credentials":   "nothing writes it",
}

type credentialWorld struct {
	t                 *testing.T
	f                 tokenWorkspaceFixture
	cookies           []*http.Cookie
	laptop            string
	tunnel, recording string // of the team
}

// credentialOrigin is a credential that a way starts from. id is the token or recipe that its sessions must carry.
type credentialOrigin struct {
	kind, bearer, refresh, id string
	seesLaptop                bool
	end                       func()
}

type sessionMaterial struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	ServerAuthorized bool   `json:"server_authorized"`
}

func tokensOf(body string) tokenResponse {
	var out struct {
		Data tokenResponse `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	return out.Data
}

func newMachineKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(pub)
}

type noAgents struct{ MCPAgents }

func (noAgents) ApproveForTeam(context.Context, string, string, string) (mcpauth.TeamAgent, error) {
	return mcpauth.TeamAgent{}, nil
}

type noMCP struct{}

func (noMCP) Verify(context.Context, string) (mcpauth.Claims, error) {
	return mcpauth.Claims{}, auth.ErrUnauthenticated
}

func (noMCP) Grant(context.Context, mcpauth.Claims, string) (mcpauth.Grant, error) {
	return mcpauth.Grant{}, auth.ErrUnauthenticated
}

func newCredentialWorld(t *testing.T) credentialWorld {
	t.Helper()
	f := newTokenWorkspaceFixture(t, func(store *db.DB, o *Options) {
		writer, cli := audit.NewWriter(store), config.Default().CLIAuth
		// One account does in seconds what the limits spread over minutes, and adds more machines than a plan has.
		cli.NetworkRequestsPerMinute, cli.GrantPollsPerMinute, cli.AccountActionsPerMinute = 10000, 10000, 10000
		limits := &o.Config.RateLimits
		limits.SDKSessionPerMinute, limits.SDKSessionBurst, limits.SignInPerMinute, limits.SignInBurst, limits.TokenFailuresPerMinute, limits.TokenFailuresBurst = 10000, 10000, 10000, 10000, 10000, 10000
		planlimits.ConfigureSDKRates(*limits)
		planlimits.Configure(config.Default().WithoutPlans().Billing.Limits, "")
		t.Cleanup(func() {
			planlimits.ConfigureSDKRates(config.Default().RateLimits)
			planlimits.Configure(config.Default().Billing.Limits, "")
		})
		o.DeviceAuth = auth.NewDeviceService(store, writer, cli, []string{"test-api-token-session-key"})
		o.DeviceAuth.ConfigureAuthorizationEncryptionKey("test-device-recovery-key")
		o.Auth = auth.NewService(store, writer, testauth.FakeSignInVerifier{}, []string{"test-api-token-key"}, true, "https://login.example.test")
		m := usermachines.New(store, writer, usermachines.Policy{PairingLifetime: time.Minute, AllowedPlatforms: []string{"linux"}}, planlimits.Everything{})
		m.ConfigureInstallationEncryption("test-installation-key")
		m.ConfigureMachineControl(nil, "https://api.example.test")
		m.ConfigureCLIAuth(cli.ClientID, cli.AllowedScopes, cli.AccessTokenLifetime, cli.RefreshTokenLifetime, "test-api-token-session-key")
		if err := m.ConfigureRuntimeRoute("runtime.example.test", 38080); err != nil {
			t.Fatal(err)
		}
		signer, err := mint.NewEphemeral(time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		enrollments := controlplane.NewEnrollmentService(store, signer, writer, "https://api.example.test", "test-enrollment-key")
		grant := func() (usermachines.HelperEnrollmentGrant, error) {
			return usermachines.HelperEnrollmentGrant{EnrollmentID: "henr_" + uuid.NewString(), HelperID: "hlp_" + uuid.NewString(), Credential: "enrollment-credential", ExpiresAt: time.Now().Add(time.Minute)}, nil
		}
		m.ConfigureHelperEnrollment(func(context.Context, string, string, string, time.Duration) (usermachines.HelperEnrollmentGrant, error) {
			return grant()
		})
		m.ConfigureAuthenticatedHelperEnrollment(
			func(ctx context.Context, actor, operation, environment string, lifetime time.Duration, guard usermachines.HelperEnrollmentAuthorityGuard) (usermachines.HelperEnrollmentGrant, error) {
				return usermachines.PersistAuthenticatedHelperEnrollment(ctx, store, environment, guard, func(ctx context.Context) (usermachines.HelperEnrollmentGrant, error) {
					grant, err := enrollments.Issue(ctx, actor, operation, environment, lifetime)
					return usermachines.HelperEnrollmentGrant{EnrollmentID: grant.EnrollmentID, HelperID: grant.HelperID, Credential: grant.Credential, ExpiresAt: grant.ExpiresAt}, err
				})
			}, nil)
		o.Machines = m
		o.Recordings = recordings.New(store, config.Default().Recordings, signer, "https://api.example.test")
		access, err := browseraccess.NewService(store, "https://login.example.test")
		if err != nil {
			t.Fatal(err)
		}
		o.BrowserAccess = &BrowserAccessHandlers{Access: access}
		o.MCPAgents, o.MCPVerifier, o.MCPAuthorizer = noAgents{}, noMCP{}, noMCP{}
		o.Config.HTTP.BrowserLoginOrigin = "https://login.example.test"
		o.BrowserTerminal = &browserterminal.Gateway{Tickets: browserterminal.TicketStore{DB: store}, Authorizer: browserterminal.MachineAuthorizer{Service: m}, AllowedOrigins: []string{"https://login.example.test"}}
	})
	f.handler = authTestOriginHandler{next: f.handler}
	w := credentialWorld{t: t, f: f, laptop: "laptop_" + uuid.NewString(), tunnel: "tun_" + uuid.NewString(), recording: "rec_" + uuid.NewString()}
	w.cookies = loginCookies(t, f.handler, f.user+":"+f.user+"@example.test:Person")
	f.exec(t, `INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, w.laptop, f.user)
	f.exec(t, `INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,public_identity_key) VALUES($1,$2,$1,'laptop','linux','amd64','/workspace','online','occupied',$3)`, w.laptop, f.user, newMachineKey(t))
	endpoint := testutil.EndpointID(w.tunnel)
	f.exec(t, `INSERT INTO tunnels(id,account_id,owner_team_id,name,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$3,$1,$4,$5,$6,$2)`, w.tunnel, f.user, f.teams[0], endpoint, "https://"+testutil.EndpointLabel(endpoint)+".example.test", w.laptop)
	f.exec(t, `INSERT INTO session_recordings(id,team_id,machine_id,machine_name,session_id,trigger,key_generation,started_at) VALUES($1,$2,$3,'m','none','rule',1,now())`, w.recording, f.teams[0], w.laptop)
	return w
}

func (w credentialWorld) must(method, path, bearer, body string) string {
	w.t.Helper()
	status, code, answer := w.f.do(w.t, method, path, bearer, body)
	if status >= 300 {
		w.t.Fatalf("%s %s = %d %s", method, path, status, code)
	}
	return answer
}

func (w credentialWorld) origin(kind string) credentialOrigin {
	w.t.Helper()
	team := workspace.Scope{ID: w.f.teams[0], TeamID: w.f.teams[0]}
	switch kind {
	case byPerson:
		session := approveDevice(w.t, w.f.handler, w.cookies, authorizeDevice(w.t, w.f.handler))
		return credentialOrigin{kind: kind, bearer: session.AccessToken, refresh: session.RefreshToken, seesLaptop: true}
	case byRecipe:
		secret, err := recipe.NewToken("")
		if err != nil {
			w.t.Fatal(err)
		}
		id := "rcp_" + uuid.NewString()
		w.f.store.SetEncryptionKey("test-encryption-key")
		sealed, err := w.f.store.SealRecipe("", []byte(`{"expires":"90d"}`))
		if err != nil {
			w.t.Fatal(err)
		}
		w.f.exec(w.t, `INSERT INTO recipes(id,token_id,account_id,team_id,name,sealed,auth_hash,expires_at) VALUES($1,$2,$3,$4,$2,$6,$5,now()+interval '1 hour')`, id, secret.ID, w.f.user, team.ID, recipe.AuthHash(secret.Auth()), sealed)
		in, _ := json.Marshal(map[string]any{"token_id": secret.ID, "auth": secret.Auth(), "client_label": "ci", "device_type": "server", "os": "linux"})
		session := tokensOf(w.must(http.MethodPost, "/v1/auth/recipe-sessions", "", string(in)))
		return credentialOrigin{kind: kind, bearer: session.AccessToken, refresh: session.RefreshToken, id: id,
			end: func() { w.f.exec(w.t, `UPDATE recipes SET revoked_at=now(),revoked_by=account_id WHERE id=$1`, id) }}
	}
	if kind == byPersonalSession {
		team = workspace.Scope{ID: "personal"}
	}
	made, secret, err := w.f.tokens.Create(w.t.Context(), w.f.user, team, apitokens.CreateInput{Name: "ci-" + uuid.NewString()}, "")
	if err != nil {
		w.t.Fatal(err)
	}
	o := credentialOrigin{kind: kind, bearer: secret, id: made.ID, seesLaptop: kind == byPersonalSession, end: func() {
		if _, err := w.f.tokens.Revoke(w.t.Context(), w.f.user, team, made.ID); err != nil {
			w.t.Fatal(err)
		}
	}}
	if kind != byToken {
		session := tokensOf(w.must(http.MethodPost, "/v1/auth/api-token-sessions", secret, `{"client_label":"ci","device_type":"server","os":"linux"}`))
		o.bearer, o.refresh = session.AccessToken, session.RefreshToken
	}
	return o
}

// link asks for an install command; both are "" when it is refused.
func (w credentialWorld) link(method, path, bearer string) (id, bootstrap string) {
	w.t.Helper()
	status, code, body := w.f.do(w.t, method, path, bearer, `{}`)
	var out struct {
		Data struct {
			ID    string `json:"id"`
			Token string `json:"bootstrap_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	if status >= 500 || status < 300 && out.Data.Token == "" {
		w.t.Fatalf("install command = %d %s", status, code)
	}
	return out.Data.ID, out.Data.Token
}

func (w credentialWorld) enroll(bearer string) (id, bootstrap string) {
	w.t.Helper()
	return w.link(http.MethodPost, "/v1/machine-enrollments", bearer)
}

func (w credentialWorld) tryPair(bootstrap string) (verifier, key string, status int, code string) {
	w.t.Helper()
	verifier, key = "verifier-"+uuid.NewString(), newMachineKey(w.t)
	status, code, _ = w.f.do(w.t, http.MethodPost, "/v1/machines/pairings", "", `{"enrollment_token":"`+bootstrap+`","verifier":"`+verifier+`","alias":"paired","platform":"linux","architecture":"amd64","workspace_root":"/workspace","public_identity_key":"`+key+`"}`)
	return verifier, key, status, code
}

// pair runs an install command on a new computer.
func (w credentialWorld) pair(_, bootstrap string) (verifier, key string) {
	w.t.Helper()
	if bootstrap == "" {
		return "", ""
	}
	verifier, key, status, code := w.tryPair(bootstrap)
	if status >= 300 {
		w.t.Fatalf("pairing = %d %s", status, code)
	}
	return verifier, key
}

func (w credentialWorld) tryInstall(verifier, key string) (sessionMaterial, int) {
	w.t.Helper()
	status, _, body := w.f.do(w.t, http.MethodPost, "/v1/machines/pairings/installation", "", `{"verifier":"`+verifier+`","public_identity_key":"`+key+`"}`)
	var out struct {
		Data struct {
			Session sessionMaterial `json:"client_session"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	return out.Data.Session, status
}

// install fetches what the computer gets: its pb session.
func (w credentialWorld) install(verifier, key string) sessionMaterial {
	w.t.Helper()
	if verifier == "" {
		return sessionMaterial{}
	}
	out, status := w.tryInstall(verifier, key)
	if status >= 300 || out.AccessToken == "" {
		w.t.Fatalf("installation = %d", status)
	}
	return out
}

// Whatever a credential is turned into sees no more than it does and ends with it: a computer set up with a team's token or a
// recipe must not hold a login of the person who made it (found twice: 16 November and 31 December 2026).
func TestEveryWayToACredentialKeepsItsOrigin(t *testing.T) {
	w := newCredentialWorld(t)
	for _, way := range credentialWays {
		for _, kind := range []string{byPerson, byToken, bySession, byPersonalSession, byRecipe} {
			t.Run(way.name+"/"+kind, func(t *testing.T) {
				w := w
				w.t = t
				o := w.origin(kind)
				got := way.get(w, o)
				if refused := slices.Contains(way.refused, kind); refused || got.AccessToken == "" {
					if !refused || got.AccessToken != "" {
						t.Fatalf("gives a session = %v, want %v", got.AccessToken != "", !refused)
					}
					return
				}
				var origin string
				if err := w.f.store.SQL().QueryRowContext(t.Context(), `SELECT coalesce(api_token_id,recipe_id,'') FROM cli_client_sessions WHERE user_id=$1 ORDER BY created_at DESC LIMIT 1`, w.f.user).Scan(&origin); err != nil || origin != o.id {
					t.Errorf("the session is of %q, want %q: %v", origin, o.id, err)
				}
				if kind != byPerson && !got.ServerAuthorized {
					t.Error("its pb is not told to ask the server for every action")
				}
				machines := "/v1/machines"
				if kind == byRecipe {
					machines += "?workspace=" + w.f.teams[0] // a recipe's session names it
				}
				status, code, list := w.f.do(t, http.MethodGet, machines, got.AccessToken, "")
				if status != http.StatusOK || strings.Contains(list, w.laptop) != o.seesLaptop {
					t.Errorf("machines = %d %s, with the person's laptop %v, want %v", status, code, strings.Contains(list, w.laptop), o.seesLaptop)
				}
				if o.end == nil {
					return
				}
				o.end()
				if status, code, _ := w.f.do(t, http.MethodGet, machines, got.AccessToken, ""); status != http.StatusUnauthorized {
					t.Errorf("after its origin ended the session answers %d %s", status, code)
				}
				refreshDevice(t, w.f.handler, got.RefreshToken, http.StatusBadRequest)
			})
		}
	}
	for name, made := range lastingCredentials {
		path := strings.NewReplacer("TEAM", w.f.teams[0], "TUNNEL", w.tunnel, "RECORDING", w.recording).Replace(made.path)
		for _, kind := range []string{byPerson, byToken, bySession, byRecipe} {
			status, code, _ := w.f.do(t, http.MethodPost, path, w.origin(kind).bearer, made.body)
			if refused := status == http.StatusForbidden; refused != (kind != byPerson) || status == http.StatusUnauthorized || code == "not_on_this_server" || status >= 500 {
				t.Errorf("%s made by a %s = %d %s", name, kind, status, code)
			}
		}
	}
}

// A new way to a credential fails here until credentialWays, lastingCredentials or credentialTables names it.
func TestEveryWayToACredentialIsListed(t *testing.T) {
	var listed []string
	for _, way := range credentialWays {
		listed = append(listed, way.from...)
	}
	raw := regexp.MustCompile(`(?i)INSERT INTO\s+(paperboat\.)?(cli_client_sessions|cli_access_tokens|cli_refresh_tokens|user_machine_pairings)\b`)
	found := map[string]bool{}
	for _, root := range []string{"..", "../../ee", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() && entry.Name() == "dbsqlc" {
				if err == nil {
					err = filepath.SkipDir
				}
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				name := "a variable of " + path
				if fn, ok := decl.(*ast.FuncDecl); ok {
					name = fn.Name.Name
				}
				ast.Inspect(decl, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.BasicLit:
						if raw.MatchString(n.Value) {
							t.Errorf("%s: %s writes a session or a pairing itself; use one of %v", path, name, makesCredential)
						}
					case *ast.SelectorExpr: // also a function passed on, not only a call
						if slices.Contains(makesCredential, n.Sel.Name) {
							found[name] = true
						}
					case *ast.CallExpr:
						if id, ok := n.Fun.(*ast.Ident); ok && slices.Contains(makesCredential, id.Name) {
							found[name] = true
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(listed)
	listed = slices.Compact(listed)
	if got := slices.Sorted(maps.Keys(found)); !slices.Equal(got, listed) {
		t.Errorf("sessions and pairings are made in %v; credentialWays has %v", got, listed)
	}

	queries, err := filepath.Glob("../db/queries/*.sql")
	if err != nil || len(queries) == 0 {
		t.Fatalf("no queries: %v", err)
	}
	for _, path := range queries {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		name := ""
		for line := range strings.Lines(string(source)) {
			if after, ok := strings.CutPrefix(line, "-- name: "); ok {
				name, _, _ = strings.Cut(after, " ")
			}
			if raw.MatchString(line) && !slices.Contains(append(makesCredential, "CreateClientAccessToken", "CreateClientRefreshToken"), name) {
				t.Errorf("%s: query %s writes a session or a pairing; add it to makesCredential", path, name)
			}
		}
	}

	f := newTokenWorkspaceFixture(t)
	rows, err := f.store.SQL().QueryContext(t.Context(), `SELECT DISTINCT table_name FROM information_schema.columns WHERE table_schema='paperboat' AND column_name ~ '((token|secret|auth|session|credential|key|code|jti)_hash|secret_sealed)$'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	tables := map[string]bool{}
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tables[table] = true
		if credentialTables[table] == "" {
			t.Errorf("table %s holds a credential; say in credentialTables what makes one, and test it", table)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for table := range credentialTables {
		if !tables[table] {
			t.Errorf("credentialTables names %s, which is gone", table)
		}
	}
}

// An install command ends with the API token that made it, at every step, and with its maker's right to add machines.
func TestAnInstallCommandEndsWithItsToken(t *testing.T) {
	w := newCredentialWorld(t)
	boss := "boss_" + w.f.user
	w.f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, boss)
	w.f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, w.f.teams[0], boss)
	for name, end := range map[string]func(o credentialOrigin){
		"revoked": func(o credentialOrigin) { o.end() },
		"expired": func(o credentialOrigin) {
			w.f.exec(t, `UPDATE api_tokens SET created_at=now()-interval '2 days',expires_at=now()-interval '1 second' WHERE id=$1`, o.id)
		},
		"its maker is no admin any more": func(credentialOrigin) {
			w.f.exec(t, `UPDATE teams SET owner_account=$2 WHERE team_id=$1`, w.f.teams[0], boss)
		},
	} {
		o := w.origin(byToken)
		id, open := w.enroll(o.bearer)
		verifier, key := w.pair(w.enroll(o.bearer))
		fetchedVerifier, fetchedKey := w.pair(w.enroll(o.bearer))
		w.install(fetchedVerifier, fetchedKey)
		end(o)
		_, newKey, status, code := w.tryPair(open)
		var machines int
		if err := w.f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM user_machines WHERE public_identity_key=$1`, newKey).Scan(&machines); err != nil {
			t.Fatal(err)
		}
		if status < 400 || status >= 500 || machines != 0 {
			t.Errorf("%s: its install command answers %d %s and adds %d machines", name, status, code, machines)
		}
		if got, status := w.tryInstall(verifier, key); status != http.StatusGone || got.AccessToken != "" {
			t.Errorf("%s: a computer that was just added fetches its installation = %d", name, status)
		}
		if got, status := w.tryInstall(fetchedVerifier, fetchedKey); status != http.StatusGone || got.AccessToken != "" {
			t.Errorf("%s: a computer fetches its installation again = %d", name, status)
		}
		if name == "revoked" {
			var state string
			if err := w.f.store.SQL().QueryRowContext(t.Context(), `SELECT installation_state FROM user_machine_pairings WHERE id=$1`, id).Scan(&state); err != nil || state != "cancelled" {
				t.Errorf("the open install command of a revoked token is %q: %v", state, err)
			}
		}
		w.f.exec(t, `UPDATE teams SET owner_account=$2 WHERE team_id=$1`, w.f.teams[0], w.f.user)
	}
}

// A token that its team let in goes on setting up computers when its person's company sign-in has run out.
func TestAnApprovedTokenInstallsWithoutItsPersonsCompanySignIn(t *testing.T) {
	w := newCredentialWorld(t)
	boss, team := "boss_"+w.f.user, w.f.teams[0]
	w.f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, boss)
	w.f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, boss)
	o, unapproved := w.origin(byToken), w.origin(byToken)
	_, early := w.enroll(unapproved.bearer)
	w.f.exec(t, `UPDATE api_tokens SET sso_approved_at=CASE WHEN id=$1 THEN now() END WHERE team_id=$2`, o.id, team)
	w.f.exec(t, `UPDATE team_members SET role='admin',sso_verified_at=now()-interval '2 days' WHERE team_id=$1 AND account_id=$2`, team, w.f.user)
	w.f.exec(t, `UPDATE teams SET owner_account=$2,sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, team, boss)
	verifier, key := w.pair(w.enroll(o.bearer))
	w.install(verifier, key)
	w.f.exec(t, `UPDATE user_machine_pairings SET expires_at=now()-interval '1 second' WHERE public_identity_key=$1`, key)
	w.install(verifier, key)
	if _, _, status, code := w.tryPair(early); status < 400 || status >= 500 {
		t.Errorf("the install command of a token the team has not let in = %d %s", status, code)
	}
}

// The same Idempotency-Key gives an API token no install command that its person made.
func TestAnInstallCommandAnswersOnlyItsOwnOrigin(t *testing.T) {
	w := newCredentialWorld(t)
	start := func(bearer string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/v1/machine-enrollments", strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer "+bearer)
		r.Header.Set("Idempotency-Key", "same-key")
		rec := httptest.NewRecorder()
		w.f.handler.ServeHTTP(rec, r)
		return rec
	}
	person := w.origin(byPerson)
	for range 2 {
		if rec := start(person.bearer); rec.Code != http.StatusCreated {
			t.Fatalf("the person's install command = %d", rec.Code)
		}
	}
	if rec := start(w.origin(byToken).bearer); rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "bootstrap_token") {
		t.Errorf("the same key with a team's token = %d", rec.Code)
	}
}
