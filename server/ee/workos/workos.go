// Package workos is the hosted sign-in provider: it exchanges and refreshes WorkOS sessions, and ends a person's
// WorkOS user and connected applications.
package workos

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
)

type HTTPWorkOSVerifier struct {
	BaseURL    string
	ClientID   string
	APIKey     string
	HTTPClient *http.Client
}

var workOSSessionIDPattern = regexp.MustCompile(`^session_[A-Za-z0-9]{1,128}$`)

func workOSTokenClaims(accessToken, subject string) (string, time.Time, string) {
	// These claims are consumed only from the direct, redirect-disabled WorkOS
	// token response over TLS. The access token is never accepted from a browser.
	parts := strings.Split(accessToken, ".")
	if len(parts) != 3 || len(parts[1]) > 4096 {
		return "", time.Time{}, "token_shape"
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(payload) > 4096 {
		return "", time.Time{}, "token_payload"
	}
	var claims struct {
		SID string `json:"sid"`
		Sub string `json:"sub"`
		Iss string `json:"iss"`
		Exp int64  `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return "", time.Time{}, "token_claims"
	}
	if !workOSSessionIDPattern.MatchString(claims.SID) {
		return "", time.Time{}, "session_id"
	}
	if claims.Sub != subject {
		return "", time.Time{}, "subject_mismatch"
	}
	issuer, err := url.Parse(claims.Iss)
	if err != nil || issuer.Scheme != "https" || issuer.Host == "" || issuer.User != nil {
		return "", time.Time{}, "issuer"
	}
	if claims.Exp <= time.Now().Unix() {
		return "", time.Time{}, "expired_access_token"
	}
	return claims.SID, time.Unix(claims.Exp, 0).UTC(), ""
}

func (v HTTPWorkOSVerifier) LogoutURL(sessionID string) string {
	if !workOSSessionIDPattern.MatchString(sessionID) {
		return ""
	}
	base, err := url.Parse(v.BaseURL)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return ""
	}
	base.Path = "/user_management/sessions/logout"
	base.RawPath = ""
	base.RawQuery = url.Values{"session_id": {sessionID}}.Encode()
	return base.String()
}

func (v HTTPWorkOSVerifier) VerifyCallback(ctx context.Context, input auth.CallbackInput) (auth.SignInProfile, error) {
	if strings.TrimSpace(v.BaseURL) == "" || strings.TrimSpace(v.ClientID) == "" || strings.TrimSpace(v.APIKey) == "" {
		return auth.SignInProfile{}, errors.New("workos base URL, client ID, and API key must be configured")
	}
	return v.authenticate(ctx, map[string]string{"client_id": v.ClientID, "client_secret": v.APIKey, "code": input.Code, "grant_type": "authorization_code", "code_verifier": input.CodeVerifier})
}

func (v HTTPWorkOSVerifier) RefreshSession(ctx context.Context, refreshToken string) (auth.SignInProfile, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return auth.SignInProfile{}, auth.ErrProviderSessionEnded
	}
	return v.authenticate(ctx, map[string]string{"client_id": v.ClientID, "client_secret": v.APIKey, "refresh_token": refreshToken, "grant_type": "refresh_token"})
}

func (v HTTPWorkOSVerifier) authenticate(ctx context.Context, payload map[string]string) (auth.SignInProfile, error) {
	client := v.HTTPClient
	if client == nil {
		client = serverdiagnostics.DefaultProviderClient("workos")
	}
	// Do not forward the authorization code, PKCE verifier or client secret to a redirect.
	boundedClient := *client
	boundedClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &boundedClient
	if strings.TrimSpace(payload["code_verifier"]) == "" {
		delete(payload, "code_verifier")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return auth.SignInProfile{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(v.BaseURL, "/")+"/user_management/authenticate", bytes.NewReader(body))
	if err != nil {
		return auth.SignInProfile{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return auth.SignInProfile{}, &auth.SignInError{Reason: "provider_transport", Cause: err}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		if payload["grant_type"] == "refresh_token" && res.StatusCode == http.StatusBadRequest {
			var providerError struct {
				Error string `json:"error"`
			}
			_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&providerError)
			if providerError.Error == "invalid_grant" || providerError.Error == "invalid_refresh_token" {
				return auth.SignInProfile{}, auth.ErrProviderSessionEnded
			}
		}
		return auth.SignInProfile{}, &auth.SignInError{Reason: "provider_http_error", HTTPStatus: res.StatusCode}
	}
	var response struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		User         struct {
			ID            string `json:"id"`
			Subject       string `json:"subject"`
			Email         string `json:"email"`
			EmailVerified bool   `json:"email_verified"`
			FirstName     string `json:"first_name"`
			LastName      string `json:"last_name"`
			Name          string `json:"name"`
		} `json:"user"`
		AuthenticationMethod string    `json:"authentication_method"`
		OrganizationID       string    `json:"organization_id"`
		Impersonator         *struct{} `json:"impersonator"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil {
		return auth.SignInProfile{}, &auth.SignInError{Reason: "response_read", Cause: err}
	}
	if len(raw) > 1<<20 {
		return auth.SignInProfile{}, &auth.SignInError{Reason: "response_size"}
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return auth.SignInProfile{}, &auth.SignInError{Reason: "response_json"}
	}
	subject := response.User.Subject
	if subject == "" {
		subject = response.User.ID
	}
	sessionID, tokenExpiry, claimError := workOSTokenClaims(response.AccessToken, subject)
	if claimError != "" {
		return auth.SignInProfile{}, &auth.SignInError{Reason: claimError}
	}
	if response.RefreshToken == "" {
		return auth.SignInProfile{}, &auth.SignInError{Reason: "missing_refresh_token"}
	}
	name := strings.TrimSpace(response.User.Name)
	if name == "" {
		name = strings.TrimSpace(response.User.FirstName + " " + response.User.LastName)
	}
	return auth.SignInProfile{Subject: subject, Email: response.User.Email, EmailVerified: response.User.EmailVerified, DisplayName: name, AuthenticationMethod: response.AuthenticationMethod, OrganizationID: response.OrganizationID, Impersonator: response.Impersonator != nil, SessionID: sessionID, RefreshToken: response.RefreshToken, AccessExpiresAt: tokenExpiry}, nil
}

// DeleteUser removes the WorkOS user of a deleted account. A subject WorkOS no longer knows is
// already deleted. Errors carry the HTTP status only, never the provider's response.
func (v HTTPWorkOSVerifier) DeleteUser(ctx context.Context, subject string) error {
	return v.workOSDelete(ctx, "user delete", "/user_management/users/"+url.PathEscape(subject), true)
}

// RevokeAuthorizedApplication ends every Connect authorization (and its refresh tokens) the user gave the client, so
// the client must sign in again. WorkOS deletes by the authorized application's own ID, so the user's list is read first;
// a client that is not on it has nothing left to revoke.
func (v HTTPWorkOSVerifier) RevokeAuthorizedApplication(ctx context.Context, subject, clientID string) error {
	base := "/user_management/users/" + url.PathEscape(subject) + "/authorized_applications"
	var ids []string
	after := ""
	for pages := 0; ; pages++ {
		if pages == 10 {
			return errors.New("WorkOS lists too many authorizations for the user to search")
		}
		query := "?limit=100"
		if after != "" {
			query += "&after=" + url.QueryEscape(after)
		}
		var page struct {
			Data []struct {
				ID          string `json:"id"`
				Application struct {
					ID       string `json:"id"`
					ClientID string `json:"client_id"`
				} `json:"application"`
			} `json:"data"`
			ListMetadata struct {
				After string `json:"after"`
			} `json:"list_metadata"`
		}
		raw, err := v.workOSRequest(ctx, http.MethodGet, "authorization list", base+query, false)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return fmt.Errorf("WorkOS authorization list could not be read: %w", err)
		}
		for _, item := range page.Data {
			if item.Application.ClientID != clientID {
				continue
			}
			id := item.Application.ID
			if id == "" {
				id = item.ID
			}
			ids = append(ids, id)
		}
		if after = page.ListMetadata.After; after == "" {
			break
		}
	}
	for _, id := range ids {
		if err := v.workOSDelete(ctx, "authorization revoke", base+"/"+url.PathEscape(id), true); err != nil {
			return err
		}
	}
	return nil
}

func (v HTTPWorkOSVerifier) workOSDelete(ctx context.Context, step, path string, missingIsDone bool) error {
	_, err := v.workOSRequest(ctx, http.MethodDelete, step, path, missingIsDone)
	return err
}

func (v HTTPWorkOSVerifier) workOSRequest(ctx context.Context, method, step, path string, missingIsDone bool) ([]byte, error) {
	if strings.TrimSpace(v.BaseURL) == "" || strings.TrimSpace(v.APIKey) == "" {
		return nil, errors.New("WorkOS is not configured")
	}
	client := v.HTTPClient
	if client == nil {
		client = serverdiagnostics.DefaultProviderClient("workos")
	}
	// The API key must not follow a redirect to another host.
	boundedClient := *client
	boundedClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(v.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+v.APIKey)
	res, err := boundedClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("WorkOS %s failed: %w", step, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode == http.StatusNotFound && missingIsDone {
		return nil, nil
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("WorkOS %s returned HTTP %d", step, res.StatusCode)
	}
	return body, err
}
