package e2e

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/app"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

// TestE2EServe is the server half of the CI end-to-end job (server/ee/e2e/multi/run.sh): the real application on PostgreSQL behind
// a TLS proxy, with one seeded account. It issues enrollment tokens and an API token over HTTP, writes them to
// PAPERBOAT_E2E_DIR/tokens.json, and runs until PAPERBOAT_E2E_DIR/stop exists or SIGTERM. Started again with
// tokens.json present it only serves: TestE2ECore restarts it mid-run like a deploy.
func TestE2EServe(t *testing.T) {
	directory := os.Getenv("PAPERBOAT_E2E_DIR")
	if directory == "" {
		t.Skip("CI end-to-end server only")
	}
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	// The release this server says it is, so the version of pb it names (public update-policy); unset: it names none.
	if version := os.Getenv("PAPERBOAT_E2E_SERVER_VERSION"); version != "" {
		buildinfo.Version = version
	}
	base, listen := os.Getenv("PAPERBOAT_E2E_URL"), os.Getenv("PAPERBOAT_E2E_LISTEN")
	internal := os.Getenv("PAPERBOAT_E2E_INTERNAL")
	if internal == "" {
		internal = "127.0.0.1:18080"
	}
	cfg := config.Default()
	cfg.Database = config.Database{Driver: "postgres", DSN: dsn}
	cfg.HTTP.Address, cfg.HTTP.PublicBaseURL, cfg.HTTP.BrowserLoginOrigin = internal, base, base
	cfg.HTTP.TrustedProxyCIDRs = []string{"127.0.0.1/32"} // the TLS front: clients keep their own address, as in production
	cfg.HTTP.AdminOrigin = base
	cfg.HTTP.AllowedOrigins = []string{base} // the console, as production: browser tickets are refused elsewhere
	cfg.ReleaseBaseURL = base
	cfg.ReleaseDirectory = os.Getenv("PAPERBOAT_E2E_RELEASE_DIR") // the upgrade matrix's P3 channel (release/tuf)
	// One mint key across processes, as production keeps it: the multi stage's instances and TestE2ECore's restart
	// (an ephemeral key per start would invalidate every grant the daemons hold).
	if key := os.Getenv("PAPERBOAT_E2E_MINT_KEY"); key != "" {
		cfg.Secrets.MintSigningKeys, cfg.CLIAuth.MintActiveKeyID = []string{key}, strings.SplitN(key, ":", 2)[0]
	}
	if os.Getenv("PAPERBOAT_E2E_INSTANCES") == "3" { // multi stage
		cfg.ServerInstances = 3
	}
	cfg.CLIAuth.VerificationURL, cfg.CLIAuth.MachinesURL = base+"/cli", base+"/machines"
	cfg.LocalAccessBaseDomain, cfg.RuntimeBaseDomain = "local.example.test", "runtime.example.test"
	// One public base, as production: the managed wildcard certificate covers both.
	cfg.Tunnel.BaseDomain = "public.example.test"
	// TestE2ECore's edge: claimed by the operator, certificates from Pebble.
	if acme := os.Getenv("PAPERBOAT_E2E_ACME_URL"); acme != "" {
		e2eEdgeConfig(t, &cfg, acme)
	}
	// TestE2EAppCore's job starts a Garage (tools/ci/job.sh start_garage): where problem reports are uploaded.
	if at := os.Getenv("PAPERBOAT_TEST_GARAGE_ADDRESS"); at != "" {
		cfg.Diagnostics.ObjectEndpoint, cfg.Diagnostics.ObjectInternalAddress = garageFront(t, base, at), at
		cfg.Diagnostics.ObjectRegion, cfg.Diagnostics.ObjectBucket, cfg.Diagnostics.ForcePathStyle = "garage", os.Getenv("PAPERBOAT_TEST_GARAGE_BUCKET"), true
		cfg.Secrets.DiagnosticsAccessKey, cfg.Secrets.DiagnosticsSecretKey = os.Getenv("PAPERBOAT_TEST_GARAGE_ACCESS_KEY"), os.Getenv("PAPERBOAT_TEST_GARAGE_SECRET_KEY")
	}
	migrations, err := db.Open(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	// TestE2ECore's first start in a fresh work directory (no tokens.json yet) begins from an empty schema: a testwrapper
	// retry reuses the job's database, and the previous attempt's seed made every retry fail on users_pkey in 7 s.
	// Only the single stage (its edge config); the multi stage's instances share one database while they run.
	if _, statErr := os.Stat(filepath.Join(directory, "tokens.json")); statErr != nil && os.Getenv("PAPERBOAT_E2E_ACME_URL") != "" && os.Getenv("PAPERBOAT_E2E_FOLLOWER") == "" {
		if _, err := migrations.SQL().ExecContext(context.Background(), `DROP SCHEMA IF EXISTS paperboat CASCADE`); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(context.Background(), migrations); err != nil {
		t.Fatal(err)
	}
	defer migrations.Close()
	opts := app.Options{Edition: edition(), Config: cfg}
	if os.Getenv("PAPERBOAT_E2E_ACME_URL") != "" {
		opts.CertificateRuntime = e2eCertificateRuntime(t, migrations, cfg)
		defer publishE2ENames(t, migrations, cfg)()
	}
	opts.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	application, err := app.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	running := make(chan error, 1)
	go func() { running <- application.Run(ctx) }()

	waitForStop := func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for ; ; <-tick.C {
			select {
			case err := <-running:
				if ctx.Err() != nil { // SIGTERM: Run drained and returned
					return
				}
				t.Fatalf("application stopped: %v", err)
			default:
			}
			if _, err := os.Stat(filepath.Join(directory, "stop")); err == nil {
				return
			}
		}
	}
	_, statErr := os.Stat(filepath.Join(directory, "tokens.json"))
	seeded := statErr == nil
	if os.Getenv("PAPERBOAT_E2E_FOLLOWER") != "" { // another instance of the multi stage: serve only
		waitForStop()
		return
	}
	if listen != "" { // single stage: TLS in front of the one instance; the multi stage runs TestE2EProxy
		target, _ := url.Parse("http://" + internal)
		tlsServer := &http.Server{Addr: listen, Handler: logRequests(t, httputil.NewSingleHostReverseProxy(target)), ReadHeaderTimeout: 5 * time.Second,
			TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
		go func() {
			_ = tlsServer.ListenAndServeTLS(os.Getenv("PAPERBOAT_E2E_TLS_CERT"), os.Getenv("PAPERBOAT_E2E_TLS_KEY"))
		}()
		defer tlsServer.Close()
	}

	if seeded { // a restart: the account and tokens exist
		waitForStop()
		return
	}
	// The core has its own accounts, so its people sign up as they would; a server with a sign-in provider gets them seeded.
	owner, member := e2eLogin{Session: e2eSession, CSRF: e2eCSRF}, e2eLogin{Session: e2eSession + "-2", CSRF: e2eCSRF + "-2"}
	if coreEdition {
		accounts := signUpAsPeopleDo(t, ctx, application, "http://"+internal, base)
		owner, member = accounts.Owner, accounts.Member
		raw, _ := json.Marshal(accounts)
		if err := os.WriteFile(filepath.Join(directory, "accounts.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		seedE2EAccounts(t, ctx, application)
	}
	post := func(session, csrf, path, body string) map[string]any {
		t.Helper()
		var response *http.Response
		for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(time.Second) {
			request, _ := http.NewRequest(http.MethodPost, "http://"+internal+path, strings.NewReader(body))
			request.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
			request.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: csrf})
			request.Header.Set(auth.CSRFHeaderName, csrf)
			request.Header.Set("Origin", base)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", hex.EncodeToString(hashBytes(path+body+time.Now().String())))
			if r, err := http.DefaultClient.Do(request); err == nil {
				response = r
				break
			} else if time.Now().After(deadline) {
				t.Fatalf("server did not answer: %v", err)
			}
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		var out struct{ Data map[string]any }
		if response.StatusCode >= 300 || json.NewDecoder(bytes.NewReader(raw)).Decode(&out) != nil {
			t.Fatalf("POST %s: status %d: %.300s", path, response.StatusCode, raw)
		}
		return out.Data
	}
	tokens := map[string]string{}
	// e2e-ip1..3: server/ee/e2e/multi/run.sh installpair, the curl one-liner in containers (seats: a, b, c, t and these)
	for _, name := range []string{"e2e-a", "e2e-b", "e2e-c", "e2e-ip1", "e2e-ip2", "e2e-ip3"} {
		tokens[name], _ = post(owner.Session, owner.CSRF, "/v1/machine-enrollments", `{}`)["bootstrap_token"].(string)
	}
	// e2e-t: the owner's (TestE2ECore transfers it to the team); e2e-d: the member's personal machine
	tokens["e2e-t"], _ = post(owner.Session, owner.CSRF, "/v1/machine-enrollments", `{}`)["bootstrap_token"].(string)
	tokens["e2e-d"], _ = post(member.Session, member.CSRF, "/v1/machine-enrollments", `{}`)["bootstrap_token"].(string)
	for name, value := range tokens {
		if value == "" {
			t.Fatalf("no %s issued", name)
		}
	}
	payload, _ := json.Marshal(tokens)
	if err := os.WriteFile(filepath.Join(directory, "tokens.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	waitForStop()
}

// seedE2EAccounts writes the signed-in accounts, the team and the operator of a server whose sign-in is a provider's.
func seedE2EAccounts(t *testing.T, ctx context.Context, application *app.App) {
	t.Helper()
	hash := func(value string) string { sum := sha256.Sum256([]byte(value)); return hex.EncodeToString(sum[:]) }
	account, session, csrf := "usr_e2e", e2eSession, e2eCSRF
	for _, statement := range []string{
		`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('usr_e2e','workos_e2e','e2e@example.test','active')`,
	} {
		if _, err := application.Store().SQL().ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	// TestE2ECore's team: usr_e2e owns the paid team e2e-team (machine e2e-t); usr_e2e2 is a member with a personal machine (e2e-d).
	for _, statement := range []string{
		`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('usr_e2e2','workos_e2e2','e2e2@example.test','active')`,
		// The upgrade matrix's own account (e2e_update_matrix_test.go): 22 short-lived machines never touch the seats of the others.
		`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES('` + e2eMatrixAccount + `','workos_e2e3','e2e3@example.test','active')`,
		`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES('` + e2eTeam + `','usr_e2e',1)`,
		`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES('` + e2eTeam + `','usr_e2e',1,'admin',true),('` + e2eTeam + `','usr_e2e2',1,'member',true)`,
	} {
		if _, err := application.Store().SQL().ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	// The plans of these workspaces; the core alone has none and must do without.
	plans := []string{
		`INSERT INTO paperboat.user_machine_entitlements (id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) VALUES ('ume_e2e','usr_e2e','sub_e2e','connected-test','active',7,1073741824,now()-interval '1 hour',now()+interval '1 day')`,
		// assertUDP's tunnel: the account is on Free, which has no TCP or UDP tunnels.
		`INSERT INTO paperboat.billing_workspace_grants(id,workspace_id,kind,amount,reason,created_by) VALUES('grant_e2e_udp','personal:usr_e2e','raw_tunnels',1,'e2e','e2e')`,
		// Its public temporary tunnels are fetched by code with no key, and on Free a link is open to its people only.
		`INSERT INTO paperboat.billing_workspace_grants(id,workspace_id,kind,amount,reason,created_by) VALUES('grant_e2e_open','personal:usr_e2e','public_browser',1,'e2e','e2e')`,
		`INSERT INTO paperboat.user_machine_entitlements (id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) VALUES ('ume_e2e3','` + e2eMatrixAccount + `','sub_e2e3','connected-test','active',40,1073741824,now()-interval '1 hour',now()+interval '1 day')`,
		`INSERT INTO paperboat.user_machine_entitlements (id,user_id,provider_subscription_id,product_code,state,seat_quantity,allowance_bytes,current_period_start,current_period_end) VALUES ('ume_e2e2','usr_e2e2','sub_e2e2','connected-test','active',3,1073741824,now()-interval '1 hour',now()+interval '1 day')`,
		`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES('team:` + e2eTeam + `','` + e2eTeam + `','active',5,now()-interval '1 hour',now()+interval '1 day')`,
	}
	for _, statement := range plans {
		if _, err := application.Store().SQL().ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	testutil.VerifiedWorkspaceDomain(t, application.Store().SQL(), account, "", e2eOwnDomain) // TestE2EDeviceTunnel
	for _, s := range []struct{ id, user, session, csrf string }{{"session_e2e", account, session, csrf}, {"session_e2e2", "usr_e2e2", session + "-2", csrf + "-2"}, {"session_e2e3", e2eMatrixAccount, e2eMatrixSession, e2eMatrixCSRF}} {
		if _, err := application.Store().SQL().ExecContext(ctx, `INSERT INTO paperboat.sessions(id,user_id,session_hash,csrf_hash,expires_at,workos_session_id,workos_access_expires_at) VALUES($4,$1,$2,$3,now()+interval '1 day',$4,now()+interval '1 day')`, s.user, hash(s.session), hash(s.csrf), s.id); err != nil {
			t.Fatal(err)
		}
	}
	// A signed-in operator (e2eOperatorSession) claims TestE2ECore's edge as a managed one.
	if _, err := application.Store().SQL().ExecContext(ctx, `WITH a AS (INSERT INTO paperboat.operator_accounts(id,email,password_hash) VALUES('opr_`+strings.Repeat("e2", 16)+`','operator@example.test','unused') RETURNING id)
		INSERT INTO paperboat.operator_sessions(token_hash,operator_id,csrf_hash,expires_at) SELECT $1,id,$2,now()+interval '1 day' FROM a`, hashBytes(e2eOperatorSession), hashBytes(e2eOperatorCSRF)); err != nil {
		t.Fatal(err)
	}
}

// e2eSession and e2eCSRF are the seeded console session of usr_e2e, the account TestE2ECore's machines belong to.
const e2eSession, e2eCSRF = "e2e-session", "e2e-csrf"

// e2eTeam is the seeded paid team TestE2ECore transfers e2e-t to (a team-owned machine).
const e2eTeam = "e2e-team"

// The seeded operator's session cookie and CSRF token (fixtures of a throwaway database).
const e2eOperatorSession, e2eOperatorCSRF = "e2e-operator-session", "e2e-operator-csrf"

func hashBytes(value string) []byte { sum := sha256.Sum256([]byte(value)); return sum[:] }

// e2eEdgeConfig turns on what a managed edge needs from the server: the edge control credential, private claim
// addresses (the edge is on the CI host), and managed certificates over http-01 from a Pebble ACME directory whose
// validation always passes. The secrets go to the environment references the server resolves.
func e2eEdgeConfig(t *testing.T, cfg *config.Config, acme string) {
	credential := os.Getenv("PAPERBOAT_E2E_EDGE_CREDENTIAL")
	accountKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	accountDER, err := x509.MarshalPKCS8PrivateKey(accountKey)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SelfhostAllowPrivateIngress = true
	cfg.Secrets.EdgeControlCredential = credential
	cfg.Certificates = config.Certificates{Enabled: true, DirectoryURL: acme, Issuer: "pebble", Challenge: config.CertificateChallengeHTTP01,
		AccountKeyReference: "e2e-account", MasterKeyReference: "e2e-master", DistributionCredentialReference: "e2e-distribution",
		OwnerID: "e2e", ChallengeZone: "challenge.example.test", CAAResolver: os.Getenv("PAPERBOAT_E2E_CAA_RESOLVER")}
	for reference, value := range map[string]string{
		"e2e-account":      string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: accountDER})),
		"e2e-master":       credential + "-master", // the same on every start: it seals the stored certificate keys
		"e2e-distribution": credential,
	} {
		name, err := tunnelcert.EnvironmentReferenceName("", reference)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(name, value)
	}
}

// logRequests prints one line per request so a failing run shows which route answered what.
func logRequests(t *testing.T, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		t.Logf("request method=%s path=%s status=%d %s", r.Method, r.URL.Path, recorder.status, recorder.failure.String())
	})
}

// statusRecorder keeps flushing and connection upgrades working through ResponseController.
type statusRecorder struct {
	http.ResponseWriter
	status  int
	failure bytes.Buffer // the first bytes of an error body: its code names the refusal
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}
func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status >= 400 && r.failure.Len() < 300 {
		r.failure.Write(b[:min(len(b), 300)])
	}
	return r.ResponseWriter.Write(b)
}
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// garageFront serves the Garage at address over HTTPS on the server's name, as pbh does: upload links must be https.
func garageFront(t *testing.T, base, address string) string {
	at, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := tls.LoadX509KeyPair(os.Getenv("PAPERBOAT_E2E_TLS_CERT"), os.Getenv("PAPERBOAT_E2E_TLS_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}})
	if err != nil {
		t.Fatal(err)
	}
	// The request's Host stays: the links are signed for it.
	front := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme, r.Out.URL.Host = "http", address }}}
	go func() { _ = front.Serve(listener) }()
	t.Cleanup(func() { _ = front.Close() })
	return "https://" + net.JoinHostPort(at.Hostname(), strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
}
