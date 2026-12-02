package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// InstallationTokenMinter issues GitHub App installation access tokens limited
// to one repository and one contents permission. Machines only ever receive
// these; the connected user's own token never leaves the server.
type InstallationTokenMinter interface {
	MintRepositoryToken(ctx context.Context, owner, name string, repositoryID int64, contentsPermission string) (string, time.Time, error)
}

// AppInstallationTokens mints installation tokens with the App's private key
// (POST /app/installations/{id}/access_tokens with repository_ids and
// permissions), caching each repository+permission token for well under its
// one-hour lifetime.
type AppInstallationTokens struct {
	BaseURL string
	AppID   string
	Client  *http.Client
	Now     func() time.Time

	key   *rsa.PrivateKey
	mu    sync.Mutex
	cache map[string]cachedInstallationToken
}

type cachedInstallationToken struct {
	token     string
	expiresAt time.Time
}

// installationTokenReuseMargin keeps a cached token only while it has more
// than this left, so a machine never gets one about to lapse.
const installationTokenReuseMargin = 45 * time.Minute

const maxInstallationTokenCache = 4096

// NewAppInstallationTokens parses the App private key (PKCS#1 or PKCS#8 PEM).
func NewAppInstallationTokens(baseURL, appID, privateKeyPEM string, client *http.Client) (*AppInstallationTokens, error) {
	if strings.TrimSpace(appID) == "" {
		return nil, errors.New("github app id is required")
	}
	block, _ := pem.Decode([]byte(privateKeyPEM))
	if block == nil {
		return nil, errors.New("github app private key is not PEM")
	}
	var key *rsa.PrivateKey
	if parsed, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = parsed
	} else if parsed8, err8 := x509.ParsePKCS8PrivateKey(block.Bytes); err8 == nil {
		rsaKey, ok := parsed8.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("github app private key is not RSA")
		}
		key = rsaKey
	} else {
		return nil, errors.New("github app private key is invalid")
	}
	return &AppInstallationTokens{BaseURL: baseURL, AppID: strings.TrimSpace(appID), Client: client, key: key, cache: map[string]cachedInstallationToken{}}, nil
}

func (a *AppInstallationTokens) now() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

func (a *AppInstallationTokens) base() string {
	if strings.TrimSpace(a.BaseURL) == "" {
		return "https://api.github.com"
	}
	return strings.TrimRight(a.BaseURL, "/")
}

func (a *AppInstallationTokens) httpClient() *http.Client {
	if a.Client != nil {
		return a.Client
	}
	return http.DefaultClient
}

func (a *AppInstallationTokens) appJWT() (string, error) {
	now := a.now()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": a.AppID})
	if err != nil {
		return "", err
	}
	signing := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

func (a *AppInstallationTokens) MintRepositoryToken(ctx context.Context, owner, name string, repositoryID int64, contentsPermission string) (string, time.Time, error) {
	if a == nil || a.key == nil {
		return "", time.Time{}, ErrRepositoryAccessUnavailable
	}
	if (contentsPermission != "read" && contentsPermission != "write") || repositoryID <= 0 || owner == "" || name == "" {
		return "", time.Time{}, ErrRepositoryAccessUnavailable
	}
	cacheKey := strconv.FormatInt(repositoryID, 10) + "/" + contentsPermission
	a.mu.Lock()
	if cached, ok := a.cache[cacheKey]; ok && cached.expiresAt.After(a.now().Add(installationTokenReuseMargin)) {
		a.mu.Unlock()
		return cached.token, cached.expiresAt, nil
	}
	a.mu.Unlock()

	jwt, err := a.appJWT()
	if err != nil {
		return "", time.Time{}, ErrRepositoryAccessUnavailable
	}
	var installation struct {
		ID int64 `json:"id"`
	}
	installationPath := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/installation"
	if err := a.call(ctx, http.MethodGet, installationPath, jwt, nil, http.StatusOK, &installation); err != nil {
		return "", time.Time{}, err
	}
	if installation.ID <= 0 {
		return "", time.Time{}, ErrRepoNotFound
	}
	request := map[string]any{"repository_ids": []int64{repositoryID}, "permissions": map[string]string{"contents": contentsPermission}}
	var issued struct {
		Token        string            `json:"token"`
		ExpiresAt    time.Time         `json:"expires_at"`
		Permissions  map[string]string `json:"permissions"`
		Repositories []struct {
			ID int64 `json:"id"`
		} `json:"repositories"`
	}
	tokenPath := "/app/installations/" + strconv.FormatInt(installation.ID, 10) + "/access_tokens"
	if err := a.call(ctx, http.MethodPost, tokenPath, jwt, request, http.StatusCreated, &issued); err != nil {
		return "", time.Time{}, err
	}
	// Refuse anything broader than asked: exactly one repository, contents only at the asked level.
	if issued.Token == "" || len(issued.Token) > 4096 || !issued.ExpiresAt.After(a.now()) || len(issued.Repositories) != 1 || issued.Repositories[0].ID != repositoryID {
		return "", time.Time{}, ErrRepositoryAccessUnavailable
	}
	for permission, level := range issued.Permissions {
		if permission != "contents" && permission != "metadata" {
			return "", time.Time{}, ErrRepositoryAccessUnavailable
		}
		if permission == "contents" && level != contentsPermission {
			return "", time.Time{}, ErrRepositoryAccessUnavailable
		}
		if permission == "metadata" && level != "read" {
			return "", time.Time{}, ErrRepositoryAccessUnavailable
		}
	}
	expiresAt := issued.ExpiresAt.UTC()
	a.mu.Lock()
	if len(a.cache) >= maxInstallationTokenCache {
		a.cache = map[string]cachedInstallationToken{}
	}
	a.cache[cacheKey] = cachedInstallationToken{token: issued.Token, expiresAt: expiresAt}
	a.mu.Unlock()
	return issued.Token, expiresAt, nil
}

// call maps a removed installation or one that lost the repository (404/403/422)
// to ErrRepoNotFound; anything else unexpected is ErrRepositoryAccessUnavailable.
func (a *AppInstallationTokens) call(ctx context.Context, method, path, jwt string, body any, want int, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return ErrRepositoryAccessUnavailable
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, a.base()+path, reader)
	if err != nil {
		return ErrRepositoryAccessUnavailable
	}
	request.Header.Set("Authorization", "Bearer "+jwt)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := a.httpClient().Do(request)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRepositoryAccessUnavailable, err)
	}
	defer response.Body.Close()
	limited := io.LimitReader(response.Body, 1<<20)
	switch {
	case response.StatusCode == want:
		if err := json.NewDecoder(limited).Decode(out); err != nil {
			return ErrRepositoryAccessUnavailable
		}
		return nil
	case response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusUnprocessableEntity:
		_, _ = io.Copy(io.Discard, limited)
		return ErrRepoNotFound
	default:
		_, _ = io.Copy(io.Discard, limited)
		return fmt.Errorf("%w: github status %d", ErrRepositoryAccessUnavailable, response.StatusCode)
	}
}
