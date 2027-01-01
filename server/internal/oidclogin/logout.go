package oidclogin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
)

// ErrLogoutToken says that this is not a provider's valid word that somebody's session there ended.
var ErrLogoutToken = errors.New("the logout token is not valid")

// logoutFresh is how old a logout token may be, and how far the provider's clock may be ahead.
const logoutFresh = 5 * time.Minute

// Logout is whose session ended at the provider; at least one of the two is set.
type Logout struct{ Subject, Session string }

// VerifyLogout checks a logout_token (OpenID Connect Back-Channel Logout 1.0). Whatever is wrong with it is ErrLogoutToken;
// ErrUnreachable: the provider's settings or keys could not be read, so nobody knows.
func (c *Client) VerifyLogout(ctx context.Context, p Provider, raw string) (Logout, error) {
	refuse := func(err error) (Logout, error) { return Logout{}, fmt.Errorf("%w: %w", ErrLogoutToken, err) }
	known, err := c.forLogouts().find(ctx, p.Issuer)
	if err != nil {
		return Logout{}, err
	}
	// A key everybody can read signs these, never a shared secret or nothing.
	algorithms := slices.DeleteFunc(slices.Clone(known.algorithms), func(name string) bool { return name == "none" || strings.HasPrefix(name, "HS") })
	keys := &heardKeys{KeySet: known.keys}
	token, err := oidc.NewVerifier(p.Issuer, keys, &oidc.Config{ClientID: p.ClientID, SupportedSigningAlgs: algorithms}).VerifyLogout(ctx, raw)
	if errors.Is(keys.err, ErrUnreachable) {
		return Logout{}, keys.err
	}
	if err != nil {
		return refuse(err)
	}
	if age := time.Since(token.IssuedAt); age > logoutFresh || age < -logoutFresh {
		return refuse(errors.New("it was not issued just now"))
	}
	out := Logout{Subject: token.Subject, Session: sessionName(token.SessionID)}
	if len(out.Subject) > 255 || strings.ContainsRune(out.Subject, 0) || out.Subject == "" && out.Session == "" {
		return refuse(errors.New("it names nobody"))
	}
	return out, nil
}

// heardKeys keeps why a signature was not checked: the verifier passes on only the text.
type heardKeys struct {
	oidc.KeySet
	err error
}

func (k *heardKeys) VerifySignature(ctx context.Context, raw string) (payload []byte, err error) {
	payload, k.err = k.KeySet.VerifySignature(ctx, raw)
	return payload, k.err
}

// sessionName is the sid claim, or empty when it is not one we keep.
func sessionName(claim any) string {
	name, _ := claim.(string)
	if len(name) > 255 || strings.ContainsRune(name, 0) {
		return ""
	}
	return name
}

// forLogouts is this client for logout tokens. Anybody can send one, and one with an unknown key makes us read the provider's
// keys again, so it has keys of its own and reads each address only so often; keys it has still work in between.
func (c *Client) forLogouts() *Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.logouts == nil {
		client := *c.HTTP
		client.Transport = spaced{client.Transport, ratelimit.New(12, 10, 1000)}
		c.logouts = &Client{HTTP: &client}
	}
	return c.logouts
}

type spaced struct {
	next    http.RoundTripper
	limiter *ratelimit.Limiter
}

func (s spaced) RoundTrip(r *http.Request) (*http.Response, error) {
	if ok, _ := s.limiter.Allow(r.URL.String()); !ok {
		return nil, fmt.Errorf("%w: it was asked too often", ErrUnreachable)
	}
	response, err := s.next.RoundTrip(r)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("%w: it answered %d", ErrUnreachable, response.StatusCode)
	}
	return response, nil
}
