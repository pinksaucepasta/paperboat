package teamidentity

import (
	"encoding/json"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// Company sign-in against providers we did not write (tools/ci-job.sh names their images): Dex, and Vercel's emulator as Okta,
// Google and Microsoft. Their pages are filled in as a person would. Each stands behind a test certificate, because our server
// asks no provider without HTTPS.

// front is an HTTPS address in front of a port of this machine where a provider will listen.
func (c *company) front() (address string, port int) {
	c.t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		c.t.Fatal(err)
	}
	port = l.Addr().(*net.TCPAddr).Port
	l.Close()
	target := &url.URL{Scheme: "http", Host: l.Addr().String()}
	s := httptest.NewTLSServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }})
	c.t.Cleanup(s.Close)
	c.company.OIDC = &oidclogin.Client{HTTP: oidclogin.HTTPClient(s.Client().Transport), Key: companyKey}
	return s.URL, port
}

// run starts a provider's container with config at /config.yaml, and waits until page answers.
func (c *company) run(page string, config map[string]any, args ...string) (name string) {
	c.t.Helper()
	raw, err := json.Marshal(config) // JSON is YAML
	if err != nil {
		c.t.Fatal(err)
	}
	file := filepath.Join(c.t.TempDir(), "config.yaml")
	if err = os.WriteFile(file, raw, 0o644); err != nil {
		c.t.Fatal(err)
	}
	name = "company-provider-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	c.t.Cleanup(func() {
		if c.t.Failed() {
			said, _ := exec.Command("docker", "logs", "--tail", "40", name).CombinedOutput()
			c.t.Logf("%s", said)
		}
		_ = exec.Command("docker", "rm", "-f", name).Run()
	})
	if said, err := exec.Command("docker", append([]string{"run", "-d", "--name", name, "--network", "host", "-v", file + ":/config.yaml:ro"}, args...)...).CombinedOutput(); err != nil {
		c.t.Fatalf("%v: %s", err, said)
	}
	for range 300 {
		if r, err := c.company.OIDC.HTTP.Get(page); err == nil {
			r.Body.Close()
			if r.StatusCode == http.StatusOK {
				return name
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	c.t.Fatalf("%s did not answer", page)
	return ""
}

var (
	pageForm  = regexp.MustCompile(`(?s)<form[^>]*action="([^"]*)"[^>]*>(.*?)</form>`)
	pageField = regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)"`)
)

const providerPassword = "a person's password"

// visit opens address and signs in there as email, by password or by choosing the account, until the provider sends the
// browser back to us.
func (c *company) visit(address, email string) (code, state string) {
	c.t.Helper()
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Transport: c.company.OIDC.HTTP.Transport, Jar: jar, Timeout: 10 * time.Second, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		if strings.HasPrefix(r.URL.String(), c.company.ConsoleOrigin) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	r, err := browser.Get(address)
	for range 3 {
		if err != nil {
			c.t.Fatal(err)
		}
		page, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if back := r.Header.Get("Location"); back != "" {
			u, err := url.Parse(back)
			if err != nil || !strings.HasPrefix(back, c.callbackURL(c.team)+"?") {
				c.t.Fatalf("the provider sends %s to %q", email, back)
			}
			return u.Query().Get("code"), u.Query().Get("state")
		}
		var action string
		fields := url.Values{}
		for _, form := range pageForm.FindAllStringSubmatch(string(page), -1) {
			if strings.Contains(form[2], `type="password"`) {
				fields = url.Values{"login": {email}, "password": {providerPassword}}
			} else if !strings.Contains(form[2], ">"+email+"<") {
				continue
			}
			action = html.UnescapeString(form[1])
			for _, field := range pageField.FindAllStringSubmatch(form[2], -1) {
				fields.Set(field[1], html.UnescapeString(field[2]))
			}
		}
		to, err := r.Request.URL.Parse(action)
		if action == "" || err != nil {
			c.t.Fatalf("no way in for %s at %s (%d): %.600s", email, r.Request.URL.Path, r.StatusCode, page)
		}
		if r, err = browser.PostForm(to.String(), fields); err != nil {
			c.t.Fatal(err)
		}
	}
	c.t.Fatalf("%s goes round in circles", email)
	return "", ""
}

// setUp makes the provider the team's: domain, settings, and the owner's test sign-in on its page.
func (c *company) setUp(in OIDCSettings) {
	c.t.Helper()
	c.record(c.owner, c.team)
	if _, err := c.VerifyDomain(c.ctx, c.owner, c.team, c.domain); err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.SaveOIDC(c.ctx, c.owner, c.team, in); err != nil {
		c.t.Fatal(err)
	}
	address, cookie, err := c.StartTest(c.ctx, c.owner, c.team)
	if err != nil {
		c.t.Fatal(err)
	}
	code, state := c.visit(address, "owner@"+c.domain)
	if out, err := c.FinishCompanySignIn(c.ctx, c.team, code, state, cookie, c.owner); err != nil || out.State != StateTested {
		c.t.Fatalf("the test sign-in: %+v %v", out, err)
	}
}

// arrive is somebody with the account user open, or nobody, who signs in at the provider as email.
func (c *company) arrive(user, email string) (SignedIn, error) {
	c.t.Helper()
	account := AccountWork
	if user != "" {
		account = AccountThis
	}
	address, cookie, err := c.StartCompanySignIn(c.ctx, c.team, account, user, "")
	if err != nil {
		return SignedIn{}, err
	}
	code, state := c.visit(address, email)
	return c.FinishCompanySignIn(c.ctx, c.team, code, state, cookie, user)
}

// newcomer signs in twice as an invited person nobody knew: one account, made for the address.
func (c *company) newcomer(email string) {
	c.t.Helper()
	c.invite(email)
	first, err := c.arrive("", email)
	if err != nil || first.Session == nil {
		c.t.Fatalf("an invited person: %+v %v", first, err)
	}
	c.is(true, "the account has the address", `SELECT EXISTS(SELECT 1 FROM paperboat.users WHERE id=$1 AND primary_email=$2)`, first.Session.UserID, email)
	if again, err := c.arrive("", email); err != nil || again.Session == nil || again.Session.UserID != first.Session.UserID {
		c.t.Fatalf("the same person again: %+v %v", again, err)
	}
}

func image(t *testing.T, name string) string {
	t.Helper()
	image := os.Getenv(name)
	if image == "" {
		t.Skip("requires the provider images of tools/ci-job.sh")
	}
	return image
}

func TestPostgresCompanySignInAtDex(t *testing.T) {
	dex := image(t, "PAPERBOAT_TEST_DEX_IMAGE")
	c := newCompany(t)
	issuer, port := c.front()
	hash, err := bcrypt.GenerateFromPassword([]byte(providerPassword), bcrypt.DefaultCost) // Dex takes no cheaper one
	if err != nil {
		t.Fatal(err)
	}
	people := []map[string]any{}
	for _, email := range []string{"owner@" + c.domain, "anna@" + c.domain, "lisa@" + c.domain, "unconfirmed@" + c.domain, "guest@else.test"} {
		people = append(people, map[string]any{"email": email, "hash": string(hash), "username": email, "userID": "dex-" + email, "emailVerified": !strings.HasPrefix(email, "unconfirmed"), "groups": []string{"engineering"}})
	}
	name := c.run(issuer+"/.well-known/openid-configuration", map[string]any{
		"issuer": issuer, "storage": map[string]any{"type": "memory"}, "web": map[string]any{"http": "127.0.0.1:" + strconv.Itoa(port)},
		"oauth2": map[string]any{"skipApprovalScreen": true}, "enablePasswordDB": true, "staticPasswords": people,
		"staticClients": []map[string]any{{"id": "paperboat", "secret": "client secret", "name": "Paperboat", "redirectURIs": []string{c.callbackURL(c.team)}}},
	}, dex, "dex", "serve", "/config.yaml")
	c.setUp(OIDCSettings{Kind: KindOther, Address: issuer, ClientID: "paperboat", ClientSecret: "client secret"})

	anna := c.account("company_anna_"+c.x, "anna@"+c.domain, true)
	c.member(c.team, anna, "member")
	c.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=60 WHERE team_id=$1`, c.team)
	c.refused("before the company sign-in", teams.ErrSSORequired, c.guard(anna))
	signIn := func(what string) {
		t.Helper()
		if out, err := c.arrive(anna, "anna@"+c.domain); err != nil || out.State != StateSignedIn {
			t.Fatalf("%s: %+v %v", what, out, err)
		}
		c.refused(what, nil, c.guard(anna))
	}
	signIn("the first sign-in")
	c.exec(`UPDATE paperboat.team_members SET sso_verified_at=sso_verified_at-interval '61 seconds' WHERE team_id=$1`, c.team)
	c.refused("after the time the team sets", teams.ErrSSORequired, c.guard(anna))
	signIn("signing in again")
	var first *AccountFirstError
	if _, err = c.arrive("", "anna@"+c.domain); !errors.As(err, &first) {
		t.Fatalf("anna's own account, signed out: %v", err)
	}
	c.newcomer("lisa@" + c.domain)
	_, err = c.arrive("", "unconfirmed@"+c.domain)
	c.refused("an address Dex does not confirm", ErrNoEmail, err)
	_, err = c.arrive("", "guest@else.test")
	c.refused("somebody from outside", ErrNotCompanyAddress, err)

	// Dex is switched off while somebody is on their way, and stays off.
	address, cookie, err := c.StartCompanySignIn(c.ctx, c.team, AccountThis, anna, "")
	if err != nil {
		t.Fatal(err)
	}
	code, state := c.visit(address, "anna@"+c.domain)
	if said, err := exec.Command("docker", "stop", "-t", "1", name).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, said)
	}
	_, err = c.FinishCompanySignIn(c.ctx, c.team, code, state, cookie, anna)
	c.refused("switched off on the way", oidclogin.ErrRefused, err)
	c.company.OIDC = &oidclogin.Client{HTTP: c.company.OIDC.HTTP, Key: companyKey} // what it published is not remembered for ever
	_, _, err = c.StartCompanySignIn(c.ctx, c.team, AccountThis, anna, "")
	c.refused("switched off", oidclogin.ErrUnreachable, err)
	c.exec(`UPDATE paperboat.team_members SET sso_verified_at=NULL WHERE team_id=$1`, c.team)
	c.refused("a member without the provider", teams.ErrSSORequired, c.guard(anna))
	c.refused("the owner without the provider", nil, c.guard(c.owner))
}

func TestPostgresCompanySignInAtEmulatedProviders(t *testing.T) {
	node, dir := image(t, "PAPERBOAT_TEST_NODE_IMAGE"), os.Getenv("PAPERBOAT_TEST_EMULATE_DIR")
	const tenant, otherTenant = "7c9a1d52-3b0e-4f0c-9a57-1f2e3d4c5b6a", "0b5e7f10-8a2d-4c61-b3f4-9d8e7c6b5a40"
	emulate := func(t *testing.T, service string, settings func(c *company, base string) (OIDCSettings, []map[string]any)) (*company, OIDCSettings) {
		c := newCompany(t)
		base, port := c.front()
		in, people := settings(c, base)
		in.ClientID, in.ClientSecret = "paperboat", "client secret"
		_, issuer, err := c.company.issuer(in.Kind, in.Address)
		if err != nil {
			t.Fatal(err)
		}
		client := map[string]any{"client_id": in.ClientID, "client_secret": in.ClientSecret, "name": "Paperboat", "redirect_uris": []string{c.callbackURL(c.team)}}
		if service == "okta" {
			client["auth_server_id"] = "default"
		}
		c.run(issuer+"/.well-known/openid-configuration", map[string]any{service: map[string]any{"users": people, "oauth_clients": []any{client}}},
			"-v", dir+":/app:ro", node, "node", "/app/node_modules/emulate/dist/index.js", "start", "--service", service, "--port", strconv.Itoa(port), "--base-url", base, "--seed", "/config.yaml")
		return c, in
	}
	t.Run("okta", func(t *testing.T) {
		c, in := emulate(t, "okta", func(c *company, base string) (OIDCSettings, []map[string]any) {
			var people []map[string]any
			for _, who := range []string{"owner@" + c.domain, "lisa@" + c.domain, "guest@else.test"} {
				people = append(people, map[string]any{"login": who, "email": who, "first_name": "Lisa", "last_name": "Miller"})
			}
			return OIDCSettings{Kind: KindOkta, Address: base + "/oauth2/default"}, people
		})
		c.setUp(in)
		c.newcomer("lisa@" + c.domain)
		_, err := c.arrive("", "guest@else.test")
		c.refused("somebody from outside", ErrNotCompanyAddress, err)
	})
	t.Run("google", func(t *testing.T) {
		c, in := emulate(t, "google", func(c *company, base string) (OIDCSettings, []map[string]any) {
			c.company.Google = base
			return OIDCSettings{Kind: KindGoogle}, []map[string]any{
				{"email": "owner@" + c.domain, "email_verified": true, "hd": c.domain}, {"email": "lisa@" + c.domain, "email_verified": true, "hd": c.domain},
				{"email": "private@" + c.domain, "email_verified": true, "hd": ""}, {"email": "other@" + c.domain, "email_verified": true, "hd": "else.test"},
			}
		})
		c.setUp(in)
		c.newcomer("lisa@" + c.domain)
		// Everybody's Google accounts come from the same issuer: only those of the company's own Workspace count.
		for _, who := range []string{"private", "other"} {
			_, err := c.arrive("", who+"@"+c.domain)
			c.refused(who, ErrNotCompanyAddress, err)
		}
	})
	t.Run("microsoft", func(t *testing.T) {
		c, in := emulate(t, "microsoft", func(c *company, base string) (OIDCSettings, []map[string]any) {
			c.company.Microsoft = base
			return OIDCSettings{Kind: KindMicrosoft, Address: tenant}, []map[string]any{
				{"email": "owner@" + c.domain, "tenant_id": tenant}, {"email": "lisa@" + c.domain, "tenant_id": tenant},
				{"email": "evil@" + c.domain, "tenant_id": otherTenant},
			}
		})
		c.setUp(in)
		c.newcomer("lisa@" + c.domain)
		// Every tenant signs with the same keys, and an admin of another one writes any address: the issuer names the tenant.
		_, err := c.arrive("", "evil@"+c.domain)
		c.refused("somebody of another tenant", oidclogin.ErrRefused, err)
	})
}
