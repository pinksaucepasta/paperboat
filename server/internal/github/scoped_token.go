package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
		return "", time.Time{}, ErrRepositoryAccessUnavailable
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
		return "", time.Time{}, ErrRepositoryAccessUnavailable
	}
	if !permissionsExactly(scoped.Installation.Permissions, contentsPermission) {
		return "", time.Time{}, ErrRepositoryAccessUnavailable
	}
	// Confirm with the narrowed token itself that it reaches exactly that one repository.
	var visible struct {
		TotalCount   int `json:"total_count"`
		Repositories []struct {
			ID int64 `json:"id"`
		} `json:"repositories"`
	}
	if err := h.call(ctx, http.MethodGet, "/user/installations/repositories?per_page=2", false, scoped.Token, nil, &visible); err != nil {
		return "", time.Time{}, ErrRepositoryAccessUnavailable
	}
	if visible.TotalCount != 1 || len(visible.Repositories) != 1 || visible.Repositories[0].ID != repositoryID {
		return "", time.Time{}, ErrRepositoryAccessUnavailable
	}
	expiresAt := h.now().Add(15 * time.Minute)
	if scoped.ExpiresAt != nil {
		if !scoped.ExpiresAt.After(h.now()) {
			return "", time.Time{}, ErrRepositoryAccessUnavailable
		}
		if scoped.ExpiresAt.Before(expiresAt) {
			expiresAt = scoped.ExpiresAt.UTC()
		}
	}
	return scoped.Token, expiresAt, nil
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
// unexpected is ErrRepositoryAccessUnavailable. Never logs bodies or tokens.
func (h HTTPScopedTokens) call(ctx context.Context, method, path string, basic bool, bearer string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return ErrRepositoryAccessUnavailable
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, h.base()+path, reader)
	if err != nil {
		return ErrRepositoryAccessUnavailable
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
		return fmt.Errorf("%w: github request failed", ErrRepositoryAccessUnavailable)
	}
	defer response.Body.Close()
	limited := io.LimitReader(response.Body, 1<<20)
	switch response.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if err := json.NewDecoder(limited).Decode(out); err != nil {
			return ErrRepositoryAccessUnavailable
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		_, _ = io.Copy(io.Discard, limited)
		return ErrRepoNotFound
	default:
		_, _ = io.Copy(io.Discard, limited)
		return fmt.Errorf("%w: github status %d", ErrRepositoryAccessUnavailable, response.StatusCode)
	}
}
