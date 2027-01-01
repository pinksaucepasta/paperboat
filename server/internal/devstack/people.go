package devstack

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/signin"
)

// OperatorCookieName is the admin panel's session cookie.
const OperatorCookieName = "pb-operator-session"

// Browser calls the server's routes as a page of the console or the admin panel does: from the page's origin, keeping the cookies.
type Browser struct {
	API, Origin  string
	Client       *http.Client
	Cookies      map[string]string
	OperatorCSRF string // set in the admin panel
}

// Call sends body as JSON and returns the answer's data. A server that does not answer yet is asked again for a minute.
func (b *Browser) Call(ctx context.Context, method, path string, body any, headers ...string) (map[string]any, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var response *http.Response
	for deadline := time.Now().Add(time.Minute); ; {
		request, err := http.NewRequestWithContext(ctx, method, b.API+path, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		for name, value := range b.Cookies {
			request.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		csrf := b.OperatorCSRF
		if csrf == "" {
			csrf = b.cookie(auth.CSRFCookieName)
		}
		request.Header.Set(auth.CSRFHeaderName, csrf)
		request.Header.Set("Origin", b.Origin)
		request.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(headers); i += 2 {
			request.Header.Set(headers[i], headers[i+1])
		}
		if response, err = b.Client.Do(request); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the server did not answer: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if response.StatusCode >= 300 {
		return nil, fmt.Errorf("%s %s: status %d: %.400s", method, path, response.StatusCode, answer)
	}
	for _, c := range response.Cookies() {
		b.Cookies[c.Name] = c.Value
	}
	var out struct{ Data map[string]any }
	if len(answer) > 0 {
		if err := json.Unmarshal(answer, &out); err != nil {
			return nil, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return out.Data, nil
}

// Operate is a change in the admin panel, which confirms its target.
func (b *Browser) Operate(ctx context.Context, method, path, target string, body any) (map[string]any, error) {
	return b.Call(ctx, method, path, body, "Operator-Target", target, "Operator-Reason", "development", "Idempotency-Key", "dev-"+rand.Text())
}

// cookie is the value of the cookie called name on an https console, or of the one an http console has instead.
func (b *Browser) cookie(name string) string {
	if value := b.Cookies[name]; value != "" {
		return value
	}
	return b.Cookies[map[string]string{auth.SessionCookieName: auth.DevSessionCookieName, auth.CSRFCookieName: auth.DevCSRFCookieName}[name]]
}

// Session is the page's session and CSRF token, or an error when it is not signed in to the console.
func (b *Browser) Session() (session, csrf string, err error) {
	if session, csrf = b.cookie(auth.SessionCookieName), b.cookie(auth.CSRFCookieName); session == "" || csrf == "" {
		return "", "", errors.New("the console is not signed in")
	}
	return session, csrf, nil
}

// People are who starts a new server: its admin, who makes a team, and the person they invite.
type People struct {
	AdminEmail, AdminPassword   string
	MemberEmail, MemberPassword string
	TeamID, TeamName            string
}

// SignedUp are the pages People are signed in on afterwards, and the admin's second factor.
type SignedUp struct {
	Admin, Owner, Member *Browser // the admin panel, and the console of the same person and of the member
	TOTPSecret           string
	RecoveryCodes        []string // what is left of them
}

// SignUp starts a new server the way its owner does, over the routes the two web apps call: the one-time link of
// `paperboat-server admin link`, a password and a second factor for the admin, their sign-in to the console, a team, an
// invitation handed over as a link (this server sends no mail), and the second person joining with it.
func SignUp(ctx context.Context, store *db.DB, client *http.Client, api, console, admin string, who People) (SignedUp, error) {
	page := func(origin string) *Browser {
		return &Browser{API: api, Origin: origin, Client: client, Cookies: map[string]string{}}
	}
	out := SignedUp{Admin: page(admin), Owner: page(console), Member: page(console)}
	var link string
	if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		link, _, err = signin.AdminLinkTx(ctx, tx, admin, who.AdminEmail, false) // what the command runs
		return err
	}); err != nil {
		return out, fmt.Errorf("make the admin's link: %w", err)
	}
	opened, err := out.Admin.useLink(ctx, link, "Owner", who.AdminPassword)
	if err != nil {
		return out, err
	}
	if err := wantState(opened, "second_factor_setup"); err != nil {
		return out, err
	}
	out.Admin.OperatorCSRF, _ = opened["csrf_token"].(string)
	enrolled, err := out.Admin.Call(ctx, http.MethodPost, "/v1/operator/mfa/enroll", nil)
	if err != nil {
		return out, err
	}
	out.TOTPSecret, _ = enrolled["secret"].(string)
	code, err := credentials.TOTPCode(out.TOTPSecret, time.Now())
	if err != nil {
		return out, fmt.Errorf("the admin's authenticator code: %w", err)
	}
	confirmed, err := out.Admin.Call(ctx, http.MethodPost, "/v1/operator/mfa/enroll/confirm", map[string]any{"code": code})
	if err != nil {
		return out, err
	}
	out.Admin.OperatorCSRF, _ = confirmed["csrf_token"].(string)
	codes, _ := confirmed["recovery_codes"].([]any)
	for _, code := range codes {
		out.RecoveryCodes = append(out.RecoveryCodes, fmt.Sprint(code))
	}
	if len(out.RecoveryCodes) == 0 {
		return out, errors.New("no recovery codes after setting up the second factor")
	}

	// The same account on the console: the password, then the second factor (the code above is spent, so a recovery code).
	entered, err := out.Owner.Call(ctx, http.MethodPost, "/v1/auth/password/sign-in", map[string]any{"email": who.AdminEmail, "password": who.AdminPassword})
	if err == nil {
		err = wantState(entered, "second_factor")
	}
	if err != nil {
		return out, err
	}
	if _, err := out.Owner.Call(ctx, http.MethodPost, "/v1/auth/second-factor/verify", map[string]any{"code": out.RecoveryCodes[0]}); err != nil {
		return out, err
	}
	out.RecoveryCodes = out.RecoveryCodes[1:]

	team := "/v1/teams/" + who.TeamID
	if _, err := out.Owner.Call(ctx, http.MethodPost, "/v1/teams", map[string]any{"name": who.TeamName, "team_id": who.TeamID, "operation_id": "dev-create-team"}, "Idempotency-Key", "dev-create-team"); err != nil {
		return out, err
	}
	invited, err := out.Owner.Invite(ctx, team, who.MemberEmail)
	if err != nil {
		return out, err
	}
	if _, err := out.Member.useLink(ctx, invited, "Member", who.MemberPassword); err != nil {
		return out, err
	}
	for _, person := range []*Browser{out.Owner, out.Member} {
		if _, _, err := person.Session(); err != nil {
			return out, err
		}
	}
	return out, nil
}

// Invite asks email into the team at path and returns the link to hand over.
func (b *Browser) Invite(ctx context.Context, team, email string) (string, error) {
	read, err := b.Call(ctx, http.MethodGet, team, nil)
	if err != nil {
		return "", err
	}
	operation := "dev-invite-" + rand.Text()
	invited, err := b.Call(ctx, http.MethodPost, team+"/invitations", map[string]any{"email": email, "role": "member",
		"operation_id": operation, "expected_generation": read["generation"]}, "Idempotency-Key", operation)
	if err != nil {
		return "", err
	}
	link, _ := invited["url"].(string)
	return link, nil
}

// useLink opens a one-time link of the server and chooses a password there.
func (b *Browser) useLink(ctx context.Context, link, name, password string) (map[string]any, error) {
	_, token, ok := strings.Cut(link, "#token=")
	if !ok {
		return nil, errors.New("the answer holds no one-time link")
	}
	return b.Call(ctx, http.MethodPost, "/v1/auth/links/use", map[string]any{"token": token, "name": name, "password": password})
}

func wantState(data map[string]any, state string) error {
	if got, _ := data["state"].(string); got != state {
		return fmt.Errorf("sign-in state = %q, want %q", got, state)
	}
	return nil
}
