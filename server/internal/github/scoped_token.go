package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
)

// RepositoryTokenScoper narrows a connected user's GitHub App user token to
// one repository and one contents permission. Machines only ever receive the
// narrowed token; the stored user token never leaves the server.
type RepositoryTokenScoper interface {
	ScopeRepositoryToken(ctx context.Context, userToken, ownerLogin string, repositoryID int64, contentsPermission string) (string, time.Time, error)
}

// HTTPScopedTokens calls POST /applications/{client_id}/token/scoped
// (Basic client_id:client_secret) and verifies the result covers only the
// asked repository at the asked contents level.
type HTTPScopedTokens struct {
	BaseURL      string
	ClientID     string
	ClientSecret string
	Client       *http.Client
	Now          func() time.Time
}

func (h HTTPScopedTokens) now() time.Time {
	if h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

func (h HTTPScopedTokens) base() string {
	if strings.TrimSpace(h.BaseURL) == "" {
		return "https://api.github.com"
	}
	return strings.TrimRight(h.BaseURL, "/")
}

func (h HTTPScopedTokens) httpClient() *http.Client {
	if h.Client != nil {
		return h.Client
	}
	return serverdiagnostics.DefaultProviderClient("github")
}

func (h HTTPScopedTokens) ScopeRepositoryToken(ctx context.Context, userToken, ownerLogin string, repositoryID int64, contentsPermission string) (string, time.Time, error) {
	if (contentsPermission != "read" && contentsPermission != "write") || repositoryID <= 0 || ownerLogin == "" || userToken == "" ||
		strings.TrimSpace(h.ClientID) == "" || strings.TrimSpace(h.ClientSecret) == "" || strings.ContainsAny(h.ClientID, "/?#") {
		return "", time.Time{}, unavailable("scoped-token request is invalid or the GitHub App client is not configured")
	}
	request := map[string]any{
		"access_token":   userToken,
		"target":         ownerLogin,
		"repository_ids": []int64{repositoryID},
		"permissions":    map[string]string{"contents": contentsPermission},
	}
	var scoped struct {
		Token        string     `json:"token"`
		ExpiresAt    *time.Time `json:"expires_at"`
		Installation struct {
			Permissions         map[string]string `json:"permissions"`
			RepositorySelection string            `json:"repository_selection"`
		} `json:"installation"`
	}
	if err := h.call(ctx, http.MethodPost, "/applications/"+h.ClientID+"/token/scoped", true, "", request, &scoped); err != nil {
		return "", time.Time{}, err
	}
	if scoped.Token == "" || len(scoped.Token) > 4096 || scoped.Token == userToken || scoped.Installation.RepositorySelection != "selected" {
		return "", time.Time{}, unavailable(fmt.Sprintf("github returned no usable scoped token (repository_selection %q)", scoped.Installation.RepositorySelection))
	}
	if !permissionsExactly(scoped.Installation.Permissions, contentsPermission) {
		return "", time.Time{}, unavailable("github scoped token permissions are broader than asked")
	}
	// Confirm with the narrowed token itself that it reaches exactly that one repository. Both calls take a user access
	// token, which the scoped token is: the App installation on the target account (GET /user/installations), then the
	// repositories this token reaches through it (GET /user/installations/{installation_id}/repositories). There is no
	// GET /user/installations/repositories: GitHub answered that path 404 on every issuance (G-34 since 2026-12-02).
	installationID, err := h.scopedInstallation(ctx, scoped.Token, ownerLogin)
	if err != nil {
		return "", time.Time{}, err
	}
	var visible struct {
		TotalCount   int `json:"total_count"`
		Repositories []struct {
			ID int64 `json:"id"`
		} `json:"repositories"`
	}
	if err := h.call(ctx, http.MethodGet, "/user/installations/"+strconv.FormatInt(installationID, 10)+"/repositories?per_page=2", false, scoped.Token, nil, &visible); err != nil {
		return "", time.Time{}, fmt.Errorf("%w: checking the scoped token: %w", ErrRepositoryAccessUnavailable, err)
	}
	if visible.TotalCount != 1 || len(visible.Repositories) != 1 || visible.Repositories[0].ID != repositoryID {
		return "", time.Time{}, unavailable(fmt.Sprintf("the scoped token sees %d repositories, not exactly the asked one", visible.TotalCount))
	}
	expiresAt := h.now().Add(15 * time.Minute)
	if scoped.ExpiresAt != nil {
		if !scoped.ExpiresAt.After(h.now()) {
			return "", time.Time{}, unavailable("github scoped token is already expired")
		}
		if scoped.ExpiresAt.Before(expiresAt) {
			expiresAt = scoped.ExpiresAt.UTC()
		}
	}
	return scoped.Token, expiresAt, nil
}

// scopedInstallation is the ID of the one App installation on ownerLogin's account that the scoped token reaches.
func (h HTTPScopedTokens) scopedInstallation(ctx context.Context, token, ownerLogin string) (int64, error) {
	var listed struct {
		Installations []struct {
			ID      int64 `json:"id"`
			Account struct {
				Login string `json:"login"`
			} `json:"account"`
		} `json:"installations"`
	}
	if err := h.call(ctx, http.MethodGet, "/user/installations?per_page=100", false, token, nil, &listed); err != nil {
		return 0, fmt.Errorf("%w: checking the scoped token: %w", ErrRepositoryAccessUnavailable, err)
	}
	found := int64(0)
	for _, installation := range listed.Installations {
		if installation.ID <= 0 || !strings.EqualFold(installation.Account.Login, ownerLogin) {
			continue
		}
		if found != 0 {
			return 0, unavailable("the scoped token sees more than one installation on the repository owner")
		}
		found = installation.ID
	}
	if found == 0 {
		return 0, unavailable("the scoped token sees no installation on the repository owner")
	}
	return found, nil
}

// permissionsExactly allows contents at the asked level plus metadata:read,
// which GitHub always grants; anything else is broader than asked.
func permissionsExactly(permissions map[string]string, contents string) bool {
	if permissions["contents"] != contents {
		return false
	}
	for permission, level := range permissions {
		switch {
		case permission == "contents":
		case permission == "metadata" && level == "read":
		default:
			return false
		}
	}
	return true
}

// call maps a revoked authorization, a removed installation or a repository the
// App no longer covers (401/403/404/422) to ErrRepoNotFound; anything else
// unexpected is ErrRepositoryAccessUnavailable. The error names GitHub's status and its short error message,
// never a token or the rest of a body.
func (h HTTPScopedTokens) call(ctx context.Context, method, path string, basic bool, bearer string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return unavailable("encoding the github request failed")
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, h.base()+path, reader)
	if err != nil {
		return unavailable("building the github request failed")
	}
	if basic {
		request.SetBasicAuth(h.ClientID, h.ClientSecret)
	} else {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := h.httpClient().Do(request)
	if err != nil {
		return fmt.Errorf("%w: github request failed: %w", ErrRepositoryAccessUnavailable, err)
	}
	defer response.Body.Close()
	limited := io.LimitReader(response.Body, 1<<20)
	switch response.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if err := json.NewDecoder(limited).Decode(out); err != nil {
			return unavailable("github's response could not be decoded")
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: github status %d: %s", ErrRepoNotFound, response.StatusCode, githubMessage(limited))
	default:
		return fmt.Errorf("%w: github status %d: %s", ErrRepositoryAccessUnavailable, response.StatusCode, githubMessage(limited))
	}
}

func unavailable(reason string) error {
	return fmt.Errorf("%w: %s", ErrRepositoryAccessUnavailable, reason)
}

// githubMessage is the "message" of GitHub's error body (a short public sentence such as "Bad credentials" or an
// abuse/rate-limit notice), cut to 200 bytes; the rest of the body is dropped.
func githubMessage(body io.Reader) string {
	var parsed struct {
		Message string `json:"message"`
	}
	_ = json.NewDecoder(io.LimitReader(body, 4096)).Decode(&parsed)
	if len(parsed.Message) > 200 {
		parsed.Message = parsed.Message[:200]
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' {
			return ' '
		}
		return r
	}, parsed.Message)
}
