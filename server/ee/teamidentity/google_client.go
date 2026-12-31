package teamidentity

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"

	"github.com/pinksaucepasta/paperboat/server/ee/settings"
)

// Reading a Google Workspace with the team's own service account, which its admin gives an admin role with the two rights to
// read users and groups. There is no delegation, so the key cannot act as anybody and reaches no mail and no files.

var (
	ErrGoogleKey = errors.New("this is not the key file of a Google service account")
	errGoogleMax = errors.New("the Google Workspace has more people or groups than a team can have here")
)

// GoogleRefused is Google's own word against the key or its rights.
type GoogleRefused struct{ Reason string }

func (e *GoogleRefused) Error() string { return "Google refused: " + e.Reason }

var googleScopes = []string{
	"https://www.googleapis.com/auth/admin.directory.user.readonly",
	"https://www.googleapis.com/auth/admin.directory.group.readonly",
	"https://www.googleapis.com/auth/admin.directory.group.member.readonly",
}

// Google is where Google is asked, and with what.
type Google struct {
	settings.GoogleDirectory
	HTTP *http.Client
}

// googleKey is what counts of a key file. Its own addresses do not: this server asks only the configured ones.
type googleKey struct {
	Type       string `json:"type"`
	Email      string `json:"client_email"`
	ID         string `json:"private_key_id"`
	PrivateKey string `json:"private_key"`
}

func readGoogleKey(file string) (key googleKey, err error) {
	if len(file) > 16<<10 || json.Unmarshal([]byte(file), &key) != nil || key.Type != "service_account" || key.Email == "" || len(key.Email) > 320 || !strings.Contains(key.Email, "@") {
		return key, ErrGoogleKey
	}
	block, _ := pem.Decode([]byte(key.PrivateKey))
	if block == nil {
		return key, ErrGoogleKey
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if _, ok := parsed.(*rsa.PrivateKey); err != nil || !ok {
		return key, ErrGoogleKey
	}
	return key, nil
}

// googleSession is one read.
type googleSession struct {
	base string
	http *http.Client
}

func (g Google) session(ctx context.Context, key googleKey) googleSession {
	config := jwt.Config{Email: key.Email, PrivateKey: []byte(key.PrivateKey), PrivateKeyID: key.ID, Scopes: googleScopes, TokenURL: g.TokenURL}
	client := config.Client(context.WithValue(ctx, oauth2.HTTPClient, g.HTTP))
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // the token goes nowhere else
	return googleSession{base: strings.TrimRight(g.BaseURL, "/") + "/admin/directory/v1/", http: client}
}

const maxGoogleReply = 8 << 20

// get reads one answer. A refusal is a *GoogleRefused; anything else may go away by itself.
func (g googleSession) get(ctx context.Context, path string, query url.Values, into any) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base+path+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	answer, err := g.http.Do(r)
	var token *oauth2.RetrieveError
	if errors.As(err, &token) && token.Response != nil && token.Response.StatusCode >= 400 && token.Response.StatusCode < 500 && token.Response.StatusCode != http.StatusTooManyRequests {
		var said struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		if _ = json.Unmarshal(token.Body, &said); said.Error != "invalid_grant" && said.Description != "" {
			return &GoogleRefused{clip(said.Description, 200)}
		}
		return &GoogleRefused{"the key is not valid any more. It may have been deleted, or the service account turned off."}
	}
	if err != nil {
		return fmt.Errorf("ask Google: %w", err)
	}
	defer answer.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(answer.Body, maxGoogleReply+1))
	if err != nil || len(raw) > maxGoogleReply {
		return errors.Join(errors.New("Google's answer was not read whole"), err)
	}
	if answer.StatusCode == http.StatusOK {
		return json.Unmarshal(raw, into)
	}
	var said struct {
		Error struct {
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &said)
	busy := answer.StatusCode >= 500 || answer.StatusCode == http.StatusTooManyRequests
	for _, e := range said.Error.Errors { // Google answers 403 for its limits too
		busy = busy || strings.Contains(strings.ToLower(e.Reason), "limitexceeded") || e.Reason == "quotaExceeded"
	}
	if busy || said.Error.Message == "" {
		return fmt.Errorf("Google answered %d", answer.StatusCode)
	}
	return &GoogleRefused{clip(said.Error.Message, 200)}
}

// each reads a list page by page.
func each[T any](ctx context.Context, g googleSession, path string, query url.Values, items func([]T) error) error {
	for token := ""; ; {
		if token != "" {
			query.Set("pageToken", token)
		}
		var raw map[string]json.RawMessage
		if err := g.get(ctx, path, query, &raw); err != nil {
			return err
		}
		var list []T
		name := path[strings.LastIndexByte(path, '/')+1:]
		if raw[name] != nil {
			if err := json.Unmarshal(raw[name], &list); err != nil {
				return fmt.Errorf("read Google's %s: %w", name, err)
			}
		}
		if err := items(list); err != nil {
			return err
		}
		next := ""
		if raw["nextPageToken"] != nil {
			if err := json.Unmarshal(raw["nextPageToken"], &next); err != nil {
				return fmt.Errorf("read Google's %s: %w", name, err)
			}
		}
		if next == "" {
			return nil
		}
		if next == token {
			return fmt.Errorf("Google's %s do not end", name)
		}
		token = next
	}
}

// googleRead is a whole Workspace as far as it counts here: the people and groups of the team's domains, and who is in the
// wanted groups, through other groups too.
type googleRead struct {
	domains []string // whose people were asked for
	users   map[string]googleUser
	groups  map[string]string // the address by id
	members map[string][]string
}

type googleUser struct {
	ID        string `json:"id"`
	Email     string `json:"primaryEmail"`
	Suspended bool   `json:"suspended"`
	Archived  bool   `json:"archived"`
}

// googleID is how something of Google's is called in the team's tables.
func googleID(id string) string { return "ggl_" + id }

func (g googleSession) read(ctx context.Context, domains, wanted []string) (googleRead, error) {
	out := googleRead{domains: domains, users: map[string]googleUser{}, groups: map[string]string{}, members: map[string][]string{}}
	for _, domain := range domains {
		inDomain := func(address string) bool { return strings.HasSuffix(address, "@"+domain) }
		if err := each(ctx, g, "users", url.Values{"domain": {domain}, "maxResults": {"500"}, "fields": {"nextPageToken,users(id,primaryEmail,suspended,archived)"}}, func(list []googleUser) error {
			for _, u := range list {
				if u.Email = strings.ToLower(u.Email); u.ID != "" && inDomain(u.Email) {
					out.users[googleID(u.ID)] = u
				}
			}
			if len(out.users) > maxSCIMUsers {
				return errGoogleMax
			}
			return nil
		}); err != nil {
			return out, err
		}
		type group struct {
			ID    string `json:"id"`
			Email string `json:"email"`
		}
		if err := each(ctx, g, "groups", url.Values{"domain": {domain}, "maxResults": {"200"}, "fields": {"nextPageToken,groups(id,email)"}}, func(list []group) error {
			for _, one := range list {
				if one.Email = strings.ToLower(one.Email); one.ID != "" && inDomain(one.Email) {
					out.groups[googleID(one.ID)] = one.Email
				}
			}
			if len(out.groups) > maxSCIMGroups {
				return errGoogleMax
			}
			return nil
		}); err != nil {
			return out, err
		}
	}
	if len(out.users) == 0 {
		return out, &GoogleRefused{"it named nobody in the team’s domains."}
	}
	all := 0
	type member struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	for _, id := range wanted {
		if out.groups[id] == "" {
			continue // deleted there
		}
		if err := each(ctx, g, "groups/"+url.PathEscape(strings.TrimPrefix(id, "ggl_"))+"/members", url.Values{"includeDerivedMembership": {"true"}, "maxResults": {"200"}, "fields": {"nextPageToken,members(id,type)"}}, func(list []member) error {
			for _, m := range list {
				if _, here := out.users[googleID(m.ID)]; here && m.Type == "USER" {
					out.members[id] = append(out.members[id], googleID(m.ID))
				}
			}
			if all += len(list); all > maxSCIMMemberships {
				return errGoogleMax
			}
			return nil
		}); err != nil {
			return out, err
		}
	}
	return out, nil
}

// try asks for one person and one group, so that a wrong key or a missing right shows when the key is entered.
func (g googleSession) try(ctx context.Context, domain string) error {
	for _, kind := range []string{"users", "groups"} {
		var said json.RawMessage
		if err := g.get(ctx, kind, url.Values{"domain": {domain}, "maxResults": {"1"}, "fields": {kind + "(id)"}}, &said); err != nil {
			return err
		}
	}
	return nil
}
