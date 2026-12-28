package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A team's access token is given to every machine the policy names, so only one that reads one private repository and
// changes nothing is taken; and once it reaches anything else it is not handed out any more.
func TestATeamsAccessTokenReadsOnePrivateRepositoryOnly(t *testing.T) {
	const (
		config   = `{"id":4242,"name":"config","private":true,"default_branch":"main","clone_url":"https://github.example.test/acme/config.git","owner":{"login":"acme"}}`
		site     = `{"id":7,"name":"site","private":true,"default_branch":"main","clone_url":"https://github.example.test/acme/site.git","owner":{"login":"acme"}}`
		mayNot   = `{"message":"Resource not accessible by personal access token"}`
		noCommit = `{"message":"Object does not exist"}`
	)
	type answer struct {
		status int
		body   string
	}
	refused := answer{403, mayNot}
	var list, refs, keys answer
	token := accessTokenPrefix + strings.Repeat("s3cret", 12)
	gitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("asked without the token")
		}
		reply := answer{404, `{"message":"Not Found"}`}
		switch r.Method + " " + r.URL.Path {
		case "GET /user/repos":
			if r.URL.Query().Get("visibility") != "private" || r.URL.Query().Get("per_page") != "2" {
				t.Errorf("listed with %s", r.URL.RawQuery)
			}
			reply = list
		case "GET /user":
			w.Header().Set("github-authentication-token-expiration", "2030-01-02 03:04:05 UTC")
			reply = answer{200, `{"id":5,"login":"ana"}`}
		case "POST /repos/acme/config/git/refs":
			reply = refs
		case "POST /repos/acme/config/keys":
			reply = keys
		case "GET /repos/acme/config/commits/heads/main":
			reply = answer{200, "c0ffee"}
		case "GET /repos/acme/config/contents/shared.jsonc":
			reply = answer{200, `{"type":"file","encoding":"base64","content":"e30="}`}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.status)
		fmt.Fprint(w, reply.body)
	}))
	t.Cleanup(gitHub.Close)
	ctx, client := context.Background(), HTTPClient{BaseURL: gitHub.URL, Client: gitHub.Client()}
	service := NewService(nil, nil, client, tokenConfig())
	secretFree := func(err error) {
		t.Helper()
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Fatal("the token is in the error")
		}
	}
	one, two := answer{200, "[" + config + "]"}, answer{200, "[" + config + "," + site + "]"}
	for name, tc := range map[string]struct {
		list, refs, keys answer
		wanted           string
		want             error // nil: accepted
		unclear          bool  // refused as an outage, which names no reason
	}{
		"read only":                           {one, refused, refused, "", nil, false},
		"a new one for the repository":        {one, refused, refused, "4242", nil, false},
		"its owner is no admin":               {one, refused, answer{404, `{"message":"Not Found"}`}, "", nil, false},
		"may write contents":                  {one, answer{422, noCommit}, refused, "", ErrTokenWrites, false},
		"may write to an empty repository":    {one, answer{409, `{"message":"Git Repository is empty."}`}, refused, "", ErrTokenWrites, false},
		"may add deploy keys":                 {one, refused, answer{422, `{"message":"Validation Failed"}`}, "", ErrTokenWrites, false},
		"a second private repository":         {two, refused, refused, "", ErrTokenManyRepositories, false},
		"no private repository":               {answer{200, `[]`}, refused, refused, "", ErrTokenNoRepositories, false},
		"another repository than asked for":   {one, refused, refused, "7", ErrTokenOtherRepository, false},
		"deleted on GitHub":                   {answer{401, `{"message":"Bad credentials"}`}, refused, refused, "", ErrTokenRefused, false},
		"a rate limit is not read only":       {one, answer{403, `{"message":"You have exceeded a secondary rate limit."}`}, refused, "", nil, true},
		"an unknown answer is not read only":  {one, answer{404, `{"message":"Not Found"}`}, refused, "", nil, true},
		"an outage at the keys not read only": {one, refused, answer{502, `{}`}, "", nil, true},
	} {
		list, refs, keys = tc.list, tc.refs, tc.keys
		got, err := service.TeamTokenRepository(ctx, tc.wanted, " "+token+"\n")
		secretFree(err)
		if tc.want == nil && !tc.unclear {
			if err != nil || got.ID != "4242" || len(got.Sealed) == 0 || got.ExpiresAt.Year() != 2030 || strings.Contains(string(got.Sealed), "s3cret") {
				t.Errorf("%s: %+v %v", name, got.Repo, err)
			}
			continue
		}
		if err == nil || tc.want != nil && !errors.Is(err, tc.want) || tc.unclear && errors.Is(err, ErrTokenWrites) || got.Sealed != nil {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}

	list, refs, keys = one, refused, refused
	service.now = func() time.Time { return time.Date(2030, 1, 2, 3, 3, 30, 0, time.UTC) }
	if _, err := service.TeamTokenRepository(ctx, "", token); !errors.Is(err, ErrTokenRefused) {
		t.Fatalf("a token that ends within a minute: %v", err)
	}
	service.now = time.Now
	connected, err := service.TeamTokenRepository(ctx, "", token)
	if err != nil {
		t.Fatal(err)
	}
	if access, err := service.IssueTeamTokenAccess(ctx, connected.Sealed, "4242"); err != nil || access.Token != token {
		t.Fatalf("a machine's access: %v", err)
	}
	if file, err := service.ReadTeamTokenFile(ctx, connected.Sealed, "4242", "main", "shared.jsonc"); err != nil || file != (RepositoryFile{Commit: "c0ffee", Content: "{}"}) {
		t.Fatalf("file = %+v %v", file, err)
	}
	for name, answers := range map[string]struct {
		list  answer
		final bool
	}{
		"a second repository was added on GitHub": {two, true},
		"no repository left or made public":       {answer{200, `[]`}, true},
		"changed to another repository":           {answer{200, "[" + site + "]"}, true},
		"deleted or expired":                      {answer{401, `{"message":"Bad credentials"}`}, true},
		"an outage":                               {answer{502, `{}`}, false},
	} {
		list = answers.list
		access, err := service.IssueTeamTokenAccess(ctx, connected.Sealed, "4242")
		_, readErr := service.ReadTeamTokenFile(ctx, connected.Sealed, "4242", "main", "shared.jsonc")
		secretFree(err)
		if access.Token != "" || err == nil || readErr == nil || errors.Is(err, ErrRepositoryUnreachable) != answers.final || errors.Is(readErr, ErrRepositoryUnreachable) != answers.final {
			t.Errorf("%s: %v, %v", name, err, readErr)
		}
	}

	// The operator adds an app: the token is neither taken nor used any more. And without one an app's connection ended.
	list = one
	appConfig := tokenConfig()
	appConfig.GitHub.AppID = "1"
	withApp := NewService(nil, nil, client, appConfig)
	if _, err := withApp.TeamTokenRepository(ctx, "", token); !errors.Is(err, ErrClientNotConfigured) {
		t.Errorf("taken beside an app: %v", err)
	}
	if access, err := withApp.IssueTeamTokenAccess(ctx, connected.Sealed, "4242"); !errors.Is(err, ErrRepositoryUnreachable) || access.Token != "" {
		t.Errorf("used beside an app: %v", err)
	}
	if _, err := service.IssueTeamRepositoryAccess(ctx, 77, "4242"); !errors.Is(err, ErrRepositoryUnreachable) {
		t.Errorf("an app's connection without the app: %v", err)
	}
}
