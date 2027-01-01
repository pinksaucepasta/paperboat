//go:build linux

package appcore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// issuerCore is a signed-in core (account acct_me) whose server is handler and is its issuer itself: the renewal goes
// through auth.Source's own client, so a refused renewal must come from the test server.
func issuerCore(t *testing.T, handler http.HandlerFunc, expires time.Time) (*Core, *apiPlatform) {
	t.Helper()
	p := &apiPlatform{eventPlatform: eventPlatform{events: make(chan map[string]any, 1024)}, secrets: map[string]string{}}
	c, err := New(t.TempDir(), "https://api.example.test", "Test device", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	c.issuer = server.URL
	profile := config.Profile{Version: config.ProfileVersion, Issuer: c.issuer, CLIClientSessionID: "cli_1", MachineID: "machine_1", Account: config.Account{ID: "acct_me"}, AccessExpiresAt: expires}
	if err := c.store.Save(profile, config.Credential{AccessToken: "a", RefreshToken: "r", TokenType: "Bearer", ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
	c.session = &session{profile: profile, source: (&auth.Source{Store: c.store, Issuer: c.issuer}).WithContext(c.lifetime), issuer: c.issuer}
	return c, p
}

// revokedServer refuses every renewal for good (the session was revoked in the console) and every request as
// unauthenticated.
func revokedServer(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/auth/") {
		refuse(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	refuse(w, http.StatusUnauthorized, "unauthenticated")
}

// A session revoked on the server showed "Check the connection" and the app never went back to sign-in: the renewal's
// confirmed refusal (auth.SignedOutError) was read as a network failure, and no session event was ever sent.
func TestRevokedSessionSignsOutAndSendsTheAppToSignIn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		expires time.Time
	}{
		{"the renewal is refused", time.Now().Add(-time.Minute)},
		{"a request is refused while the access token is still valid", time.Now().Add(time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, p := issuerCore(t, revokedServer, tc.expires)
			if code := callCode(c, "machines.list", "{}"); code != "signed_out" {
				t.Fatalf("machines.list = %q; want signed_out", code)
			}
			event := waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "session" })
			if event["signedIn"] != false || event["message"] != revokedText {
				t.Fatalf("session event = %v", event)
			}
			c.mu.Lock()
			signedIn := c.session != nil
			c.mu.Unlock()
			if _, err := c.store.Load(c.issuer); signedIn || !errors.Is(err, config.ErrNoCredentials) {
				t.Fatalf("after the revocation: session %v, saved sign-in %v", signedIn, err)
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if len(p.secrets) != 0 {
				t.Fatalf("the revoked account's secrets stayed: %d", len(p.secrets))
			}
		})
	}
}

// The first 401 of a revoked phone can go to a caller nothing watches (peer registration): the brake then holds every
// later request back without a response, and the app stayed signed in until its access token ran out.
func TestRevokedSessionSignsOutAlsoWhileTheBrakeHoldsItsRequests(t *testing.T) {
	c, p := issuerCore(t, revokedServer, time.Now().Add(time.Hour))
	server, err := url.Parse(c.issuer)
	if err != nil {
		t.Fatal(err)
	}
	c.brake.Host = server.Host
	request, err := http.NewRequest(http.MethodGet, c.issuer+"/v1/machines", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer a")
	response, err := c.http.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	callCode(c, "machines.list", "{}")
	waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "session" && e["signedIn"] == false })
}

// A server that refuses this app version said "Run `pb update` to continue" inside the Android app, and a protocol
// refusal read as "Check the connection".
func TestRefusedAppVersionSaysUpdateTheAppOnce(t *testing.T) {
	for _, code := range []string{"update_required", "incompatible_client_version"} {
		t.Run(code, func(t *testing.T) {
			c, p := apiCore(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUpgradeRequired)
				_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"This Paperboat CLI version is no longer supported. Run pb update to continue."}}`))
			})
			for range 2 {
				_, err := c.Call("machines.list", "{}")
				if err == nil || !strings.Contains(err.Error(), `"code":"update_required"`) || !strings.Contains(err.Error(), "Update the app") || strings.Contains(err.Error(), "pb update") {
					t.Fatalf("machines.list = %v", err)
				}
			}
			waitEvent(t, &p.eventPlatform, func(e map[string]any) bool { return e["type"] == "update" && e["message"] == updateText })
			for len(p.events) > 0 {
				if e := <-p.events; e["type"] == "update" {
					t.Fatalf("a second update event: %v", e)
				}
			}
			if state := call(t, c, "core.state", "{}"); state["updateRequired"] != true {
				t.Fatalf("core.state = %v", state)
			}
		})
	}
}

// signInSlot saves a signed-in account in c's slot, as finishSignIn leaves it.
func signInSlot(t *testing.T, c *Core, account string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(slotDir(c.dataDir, c.slot), slotServer), []byte(c.issuer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := config.Profile{Version: config.ProfileVersion, Issuer: c.issuer, CLIClientSessionID: "cli_" + account, MachineID: "machine_" + account,
		Account: config.Account{ID: account, Email: account + "@example.test"}, AccessExpiresAt: time.Now().Add(time.Hour)}
	if err := c.store.Save(profile, config.Credential{AccessToken: "a-" + account, RefreshToken: "r-" + account, TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
}

func accountIDs(t *testing.T, c *Core) (ids []string, current string) {
	t.Helper()
	for _, item := range call(t, c, "accounts.list", "{}")["items"].([]any) {
		a := item.(map[string]any)
		if a["email"] != a["accountId"].(string)+"@example.test" {
			t.Fatalf("saved account %v lacks its own account id", a)
		}
		ids = append(ids, a["email"].(string))
		if a["current"] == true {
			current = a["email"].(string)
		}
	}
	slices.Sort(ids)
	return ids, current
}

// One account per device, and the server chosen was forgotten at sign-out. Accounts are now kept side by side and
// switched without signing in again; each keeps its own secrets, and signing one out removes only its own.
func TestSavedAccountsSwitchAndSignOutKeepEachOthersSecrets(t *testing.T) {
	dir := t.TempDir()
	p := &apiPlatform{eventPlatform: eventPlatform{events: make(chan map[string]any, 64)}, secrets: map[string]string{}}
	open := func() *Core {
		c, err := New(dir, "https://api.example.test", "Test device", p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	first := open()
	signInSlot(t, first, "alice")
	if _, err := first.Call("account.switch", `{"id":""}`); err != nil { // Add account
		t.Fatal(err)
	}
	second := open() // Kotlin reopens the core in the new slot
	if second.slot == first.slot {
		t.Fatal("Add account reopened in the signed-in slot")
	}
	if state := call(t, second, "core.state", "{}"); state["signedIn"] != false {
		t.Fatalf("the new slot is signed in: %v", state)
	}
	signInSlot(t, second, "bob")
	if ids, current := accountIDs(t, second); strings.Join(ids, ",") != "alice@example.test,bob@example.test" || current != "bob@example.test" {
		t.Fatalf("accounts = %v, current %q", ids, current)
	}
	secretsOf := func(slot string) int {
		p.mu.Lock()
		defer p.mu.Unlock()
		n := 0
		for ref := range p.secrets {
			if strings.HasPrefix(ref, slot+"/") {
				n++
			} else if !strings.Contains(ref, "/") {
				t.Errorf("a secret outside every account: %q", ref)
			}
		}
		return n
	}
	if secretsOf(first.slot) == 0 || secretsOf(second.slot) == 0 {
		t.Fatal("an account kept no secrets of its own")
	}
	aliceSecrets := secretsOf(first.slot)

	if code := callCode(second, "account.switch", `{"id":"0123456789abcdef0123456789abcdef"}`); code != "not_found" {
		t.Fatalf("switch to an unknown account = %q", code)
	}
	if _, err := second.Call("account.switch", `{"id":"`+first.slot+`"}`); err != nil {
		t.Fatal(err)
	}
	back := open()
	if _, current := accountIDs(t, back); back.slot != first.slot || current != "alice@example.test" {
		t.Fatalf("switching back opened %q", current)
	}
	if _, err := back.Call("account.switch", `{"id":"`+second.slot+`"}`); err != nil {
		t.Fatal(err)
	}
	bob := open()

	out := call(t, bob, "signOut", "{}")
	if out["accounts"] != float64(1) {
		t.Fatalf("signOut = %v", out)
	}
	if secretsOf(second.slot) != 0 || secretsOf(first.slot) != aliceSecrets {
		t.Fatalf("after bob signed out: bob %d secrets, alice %d (had %d)", secretsOf(second.slot), secretsOf(first.slot), aliceSecrets)
	}
	next := open()
	if next.slot != first.slot {
		t.Fatal("after sign-out the device did not move to the remaining account")
	}
	if ids, _ := accountIDs(t, next); strings.Join(ids, ",") != "alice@example.test" {
		t.Fatalf("accounts after bob signed out = %v", ids)
	}
	if _, err := os.Stat(slotDir(dir, second.slot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bob's slot stayed: %v", err)
	}
	if out := call(t, next, "signOut", "{}"); out["accounts"] != float64(0) {
		t.Fatalf("last signOut = %v", out)
	}
	if secretsOf(first.slot) != 0 {
		t.Fatal("alice's secrets stayed after she signed out")
	}
}

// A slot that could not be read at one start is another account still signed in: only a surely empty one is removed.
func TestAnUnreadableSlotIsKeptAndAnEmptyOneRemoved(t *testing.T) {
	dir := t.TempDir()
	unreadable, empty := "11111111111111111111111111111111", "22222222222222222222222222222222"
	if err := os.MkdirAll(filepath.Join(slotDir(dir, unreadable), slotServer), 0o700); err != nil { // reading it fails
		t.Fatal(err)
	}
	if err := os.MkdirAll(slotDir(dir, empty), 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := New(dir, "https://api.example.test", "Test device", &fakePlatform{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := os.Stat(slotDir(dir, unreadable)); err != nil {
		t.Fatalf("the unreadable slot was removed: %v", err)
	}
	if _, err := os.Stat(slotDir(dir, empty)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the empty slot stayed: %v", err)
	}
}

// The server chosen on the sign-in screen is kept across sign-out; server.set "" goes back to the build's.
func TestServerChoiceIsKeptAcrossSignOut(t *testing.T) {
	c := testCore(t)
	original := checkServer
	t.Cleanup(func() { checkServer = original })
	checkServer = func(context.Context, *Core, string) error { return nil }
	if _, err := c.Call("server.set", `{"url":"https://pb.example.test"}`); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(c.dataDir, "https://api.example.test", "Test device", &fakePlatform{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err := reopened.signOut(nil); err != nil {
		t.Fatal(err)
	}
	again, err := New(c.dataDir, "https://api.example.test", "Test device", &fakePlatform{})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.issuer != "https://pb.example.test" || !again.customServer {
		t.Fatalf("after sign-out the device is on %q, want the server chosen", again.issuer)
	}
}

// allowReports is a phone signed in to the build's own server, for a test about something else. Call it after New.
func allowReports(t *testing.T) {
	t.Helper()
	reportsAllowed.Store(true)
	t.Cleanup(func() { reportsAllowed.Store(false) })
}

// Reports, and the crash the last run left, went to us before any sign-in and from a phone with one account on our
// server and one elsewhere. They go to us only while every account signed in is on the build's own server.
func TestReportsOnlyWhileEveryAccountIsOnTheBuildsServer(t *testing.T) {
	const own, other = "https://api.example.test", "https://pb.example.test"
	crash := "panic: x\n\ngoroutine 9 [running]:\ngithub.com/pinksaucepasta/paperboat/cli/appcore.(*Core).boom(0x1)\n\t/src/cli/appcore/core.go:12 +0x1\n"
	for _, tc := range []struct {
		name       string
		accounts   []string // the server of each account signed in
		chosen     string   // the server chosen on the sign-in screen
		unreadable bool
		allowed    bool
		toServer   bool // reported to the account's own server, never to us
	}{
		{name: "not signed in"},
		{name: "own server", accounts: []string{own}, allowed: true},
		{name: "two accounts on the own server", accounts: []string{own, own}, allowed: true},
		{name: "other server", accounts: []string{other}, toServer: true},
		{name: "own and other", accounts: []string{own, other}, toServer: true},
		{name: "other and own", accounts: []string{other, own}},
		{name: "own, and a slot that cannot be read", accounts: []string{own}, unreadable: true},
		{name: "signing in to another server", chosen: other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := &sentEvents{}
			defer errorreport.Install(errorreport.NewReporterOn(sent))()
			t.Setenv("PB_TELEMETRY", "off")
			t.Cleanup(resetReports)
			// Not t.TempDir: Close does not wait for a session's last background write, which may land during the cleanup.
			dir, err := os.MkdirTemp("", "reports")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			p := &apiPlatform{eventPlatform: eventPlatform{events: make(chan map[string]any, 1024)}, secrets: map[string]string{}}
			for i, issuer := range tc.accounts {
				slot, err := newSlot(dir)
				if err == nil {
					err = chooseSlot(dir, slot)
				}
				if err != nil {
					t.Fatal(err)
				}
				signInSlot(t, &Core{dataDir: dir, slot: slot, issuer: issuer, store: slotStore(dir, p, slot)}, "acct_"+strconv.Itoa(i))
			}
			if tc.unreadable {
				if err := os.MkdirAll(filepath.Join(slotDir(dir, strings.Repeat("1", 32)), slotServer), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.chosen != "" {
				if err := os.WriteFile(filepath.Join(dir, serverFile), []byte(tc.chosen), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(dir, crashFile)
			if err := os.WriteFile(path, []byte(crash), 0o600); err != nil {
				t.Fatal(err)
			}
			lastCrash.Store(path)
			c, err := New(dir, own, "Test device", p)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_, reported := c.report("inbox", errors.New("broken"))
			sent.mu.Lock()
			events := len(sent.events)
			sent.mu.Unlock()
			want := 0
			if tc.allowed {
				want = 2 // the crash and the failure
			}
			if c.ReportsAllowed() != tc.allowed || reported != (tc.allowed || tc.toServer) || events != want {
				t.Fatalf("allowed %t, reported %t, %d events; want %t and %d", c.ReportsAllowed(), reported, events, tc.allowed, want)
			}
			if state := call(t, c, "core.state", "{}"); state["reportsAllowed"] != tc.allowed || state["reportsToServer"] != tc.toServer {
				t.Fatalf("core.state = %v", state)
			}
			if left, err := os.ReadFile(path); err != nil || len(left) != 0 {
				t.Fatalf("the crash file still holds %q, %v", left, err)
			}
			// A core opened before the phone's storage could be read decides again when the app starts.
			reportsAllowed.Store(false)
			call(t, c, "reporting.set", `{"on":true}`)
			if c.ReportsAllowed() != tc.allowed {
				t.Fatalf("at the app's start allowed = %t, want %t", c.ReportsAllowed(), tc.allowed)
			}
			if !tc.allowed {
				return
			}
			if _, err := c.endSession(nil, false); err != nil {
				t.Fatal(err)
			}
			if still := len(tc.accounts) > 1; c.ReportsAllowed() != still {
				t.Fatalf("after a sign-out allowed = %t, want %t", c.ReportsAllowed(), still)
			}
		})
	}
}

func resetReports() {
	reportsOff.Store(false)
	reportsAllowed.Store(false)
	reportsServer.Store(nil)
	errorreport.UseServer("")
}

// roundTrip is a server that answers in the test's own process.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The app with a server of the person's own sent no error reports. The core's and the app's go to that server, signed
// with the account's sign-in there and never to us, until the person turns them off.
func TestReportsGoToTheAccountsOwnServer(t *testing.T) {
	const server = "https://api.boat.example.test"
	sent := &sentEvents{}
	defer errorreport.Install(errorreport.NewReporterOn(sent))()
	t.Setenv("PB_TELEMETRY", "off")
	t.Cleanup(resetReports)
	p := &apiPlatform{eventPlatform: eventPlatform{events: make(chan map[string]any, 1024)}, secrets: map[string]string{}}
	c, err := New(t.TempDir(), "https://api.example.test", "Test device", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	reports := make(chan string, 16)
	c.reportsVia = roundTrip(func(r *http.Request) (*http.Response, error) {
		answer := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(`{"data":{"features":["client_reports"]}}`))}
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			reports <- r.URL.String() + " " + r.Header.Get("Authorization") + " " + string(body)
			answer.StatusCode = http.StatusNoContent
		}
		return answer, nil
	})
	c.issuer, c.customServer = server, true
	signInSlot(t, c, "acct_me")
	c.decideReports()
	next := func(words ...string) {
		t.Helper()
		select {
		case got := <-reports:
			for _, word := range append(words, server+"/v1/error-reports Bearer a-acct_me ", `"component":"paperboat-mobile"`) {
				if !strings.Contains(got, word) {
					t.Fatalf("report %q has no %q", got, word)
				}
			}
			if strings.Contains(got, "secret") {
				t.Fatalf("the report holds the error's text: %q", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the account's server got no report")
		}
	}
	if _, reported := c.report("inbox", errors.New("secret.txt is broken")); !reported {
		t.Fatal("the core's failure was not reported")
	}
	next()
	appError := `{"type":"StateError","file":"lib/ui/files_screen.dart","function":"FilesScreen.build","line":12}`
	call(t, c, "reporting.event", appError)
	next(`"error_type":"StateError"`, `"source_file":"lib/ui/files_screen.dart"`, `"source_line":12`)
	call(t, c, "reporting.set", `{"on":false}`)
	call(t, c, "reporting.event", appError)
	if _, reported := c.report("terminal", errors.New("broken")); reported {
		t.Fatal("turned off, a failure was reported")
	}
	select {
	case got := <-reports:
		t.Fatalf("turned off, %q was sent", got)
	case <-time.After(200 * time.Millisecond):
	}
	sent.mu.Lock()
	defer sent.mu.Unlock()
	if len(sent.events) != 0 {
		t.Fatalf("%d events came to us from an account on another server", len(sent.events))
	}
}

// Error reports had no off switch. Off, nothing is sent and no support reference is shown (it would find nothing).
func TestErrorReportsSwitchStopsReporting(t *testing.T) {
	sent := &sentEvents{}
	defer errorreport.Install(errorreport.NewReporterOn(sent))()
	t.Setenv("PB_TELEMETRY", "on")
	t.Cleanup(func() { reportsOff.Store(false); reportsAllowed.Store(false) })
	p := &apiPlatform{eventPlatform: eventPlatform{events: make(chan map[string]any, 1024)}, secrets: map[string]string{}}
	c, err := New(t.TempDir(), "https://api.example.test", "Test device", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	signInSlot(t, c, "acct_me")
	c.decideReports()
	if out := call(t, c, "reporting.set", `{"on":false}`); out["on"] != false {
		t.Fatalf("reporting.set = %v", out)
	}
	if _, err := os.Stat(filepath.Join(c.dataDir, reportsOffFile)); err != nil {
		t.Fatalf("the choice was not kept: %v", err)
	}
	if shown := c.shown("terminal", errors.New("broken")); shown.reference != "" || strings.Contains(shown.text(), "Support reference") {
		t.Fatalf("off, a failure showed %q", shown.text())
	}
	if call(t, c, "core.state", "{}")["errorReports"] != false {
		t.Fatal("core.state does not say reports are off")
	}
	sent.mu.Lock()
	n := len(sent.events)
	sent.mu.Unlock()
	if n != 0 {
		t.Fatalf("off, %d events were sent", n)
	}
	call(t, c, "reporting.set", `{"on":true}`)
	if shown := c.shown("terminal", errors.New("broken")); shown.reference == "" {
		t.Fatal("on again, a failure has no reference")
	}
	if _, err := os.Stat(filepath.Join(c.dataDir, reportsOffFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("on again, the off choice stayed: %v", err)
	}
}

// A Go panic ended the app and its stack never reached GlitchTip. The crash the runtime wrote is sent at the next
// start, and the file is emptied for the next one.
func TestCrashOfTheLastRunIsReportedAtStart(t *testing.T) {
	sent := &sentEvents{}
	reporter := errorreport.NewReporterOn(sent)
	path := filepath.Join(t.TempDir(), crashFile)
	crash := "panic: secret.txt\n\ngoroutine 9 [running]:\ngithub.com/pinksaucepasta/paperboat/cli/appcore.(*Core).boom(0x1)\n\t/src/cli/appcore/core.go:12 +0x1\n"
	if err := os.WriteFile(path, []byte(crash), 0o600); err != nil {
		t.Fatal(err)
	}
	allowReports(t)
	reportCrash(reporter, path)
	sent.mu.Lock()
	events := sent.events
	sent.mu.Unlock()
	if len(events) != 1 || events[0].Exception[0].Type != "process_panic" || events[0].Exception[0].Stacktrace.Frames[0].Function != "appcore.(*Core).boom" {
		t.Fatalf("crash events = %+v", events)
	}
	if out, err := os.ReadFile(path); err != nil || len(out) != 0 {
		t.Fatalf("crash file after start = %q, %v; want it empty for the next crash", out, err)
	}
}
