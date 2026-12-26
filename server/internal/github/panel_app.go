package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

// The GitHub App an admin of a self-hosted server makes in the admin panel, with GitHub's manifest flow: the panel posts the
// manifest to GitHub, GitHub sends the admin back with a code, and the server exchanges that for the app's credentials. The
// settings file wins over it, and a server without own accounts never reads it (UseStoredApp).

var (
	ErrAppInput    = errors.New("invalid github app request")
	ErrAppExists   = errors.New("this server has a github app already")
	ErrAppFromFile = errors.New("the github app is set in the settings file")
	ErrAppExpired  = errors.New("the way back from github is not valid any more")
	ErrAppRefused  = errors.New("github did not give the app's credentials")
	// ErrAppSecond: another admin was faster, and the app this one made on GitHub is of no use.
	ErrAppSecond = errors.New("another admin made this server's github app first")
	ErrAppNone   = errors.New("this server has no github app from the panel")
)

// appSetupLifetime is as long as GitHub keeps the code of a new app.
const appSetupLifetime = time.Hour

var (
	organizationName = regexp.MustCompile(`^[A-Za-z0-9](-?[A-Za-z0-9]){0,38}$`)
	appCode          = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	appSlug          = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,98}$`)
)

// UseStoredApp makes the app an admin made in the panel this server's app, unless its settings name one.
func (s *Service) UseStoredApp(client *http.Client) {
	s.storedApp, s.webClient = s.cfg.GitHubTokens(), client
}

// current is the service with the app in use now. Every call that depends on the app goes through it once, so that all
// API servers follow a new or a removed app at once.
func (s *Service) current(ctx context.Context) (*Service, error) {
	if !s.storedApp {
		return s, nil
	}
	now := *s
	now.storedApp = false
	var clientSecret, privateKey []byte
	err := s.db.Pool().QueryRow(ctx, `SELECT app_id::text,slug,client_id,client_secret_ciphertext,private_key_ciphertext FROM paperboat.github_app`).
		Scan(&now.cfg.GitHub.AppID, &now.cfg.GitHub.AppSlug, &now.cfg.Secrets.GitHubClientID, &clientSecret, &privateKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return &now, nil
	}
	if err != nil {
		return nil, err
	}
	if now.cfg.Secrets.GitHubClientSecret, err = secrets.Decrypt(s.cfg.Secrets.EncryptionKey, clientSecret); err != nil {
		return nil, err
	}
	key, err := secrets.Decrypt(s.cfg.Secrets.EncryptionKey, privateKey)
	if err != nil {
		return nil, err
	}
	now.app, err = s.appTokens(now.cfg.GitHub.AppID, key)
	return &now, err
}

func (s *Service) appTokens(appID, privateKey string) (*AppTokens, error) {
	return NewAppTokens(s.cfg.Providers.GitHub.BaseURL, appID, privateKey, s.webClient)
}

// HasStoredApp says whether the app in use is one from the panel.
func (s *Service) HasStoredApp(ctx context.Context) (has bool, err error) {
	if s.storedApp {
		err = s.db.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.github_app)`).Scan(&has)
	}
	return has, err
}

// PanelApp is the GitHub section of the admin panel.
type PanelApp struct {
	// Source is none, panel, or file (the settings file).
	Source string `json:"source"`
	Name   string `json:"name,omitempty"`
	URL    string `json:"url,omitempty"`
	// People and Teams have connected something, and connect it again after a change.
	People int `json:"people"`
	Teams  int `json:"teams"`
}

func (s *Service) PanelApp(ctx context.Context) (PanelApp, error) {
	if !s.storedApp {
		return PanelApp{Source: "file"}, nil
	}
	out := PanelApp{Source: "none"}
	var slug string
	err := s.db.Pool().QueryRow(ctx, `SELECT (SELECT count(DISTINCT user_id) FROM paperboat.github_accounts),(SELECT count(DISTINCT team_id) FROM paperboat.team_config_repositories),
 coalesce(max(name),''),coalesce(max(slug),'') FROM paperboat.github_app`).Scan(&out.People, &out.Teams, &out.Name, &slug)
	if slug != "" {
		out.Source, out.URL = "panel", s.webOrigin()+"/apps/"+slug
	}
	return out, err
}

// AppSetup is what the panel posts to GitHub: URL, with the manifest in a form field of that name.
type AppSetup struct {
	URL      string `json:"url"`
	Manifest string `json:"manifest"`
}

// StartApp begins making the app, on the admin's own GitHub account or an organization. session is the operator's session,
// which alone can finish it. everyone lets other GitHub accounts install the app; else only the account that owns it can.
func (s *Service) StartApp(ctx context.Context, session, organization string, everyone bool) (AppSetup, error) {
	if !s.storedApp {
		return AppSetup{}, ErrAppFromFile
	}
	host, panel := s.webOrigin(), strings.TrimRight(s.cfg.HTTP.AdminOrigin, "/")
	page := "/settings/apps/new"
	if organization != "" {
		if !organizationName.MatchString(organization) {
			return AppSetup{}, ErrAppInput
		}
		page = "/organizations/" + organization + page
	}
	if host == "" || panel == "" || session == "" {
		return AppSetup{}, ErrClientNotConfigured
	}
	if has, err := s.HasStoredApp(ctx); err != nil {
		return AppSetup{}, err
	} else if has {
		return AppSetup{}, ErrAppExists
	}
	console, err := url.Parse(s.ConsoleOrigin())
	if err != nil {
		return AppSetup{}, err
	}
	name := "Paperboat " + console.Hostname()
	manifest, err := json.Marshal(map[string]any{
		"name": name[:min(len(name), 34)], // GitHub's limit; the admin can change it there
		"url":  s.ConsoleOrigin(), "redirect_url": panel + "/settings/github", "callback_urls": []string{s.DefaultCallbackURL()},
		// GitHub installs and signs in in one step (ConnectURL), and then uses the callback address instead of a setup address.
		"request_oauth_on_install": true, "public": everyone,
		"hook_attributes": map[string]any{"url": s.cfg.HTTP.PublicBaseURL, "active": false},
		// Administration makes a person's config repository (ProvisionConfigRepo).
		"default_permissions": map[string]string{"contents": "write", "administration": "write", "metadata": "read"},
	})
	if err != nil {
		return AppSetup{}, err
	}
	state := credentials.Token()
	if _, err = s.db.Pool().Exec(ctx, `DELETE FROM paperboat.github_app_setups WHERE expires_at<now()`); err != nil {
		return AppSetup{}, err
	}
	if _, err = s.db.Pool().Exec(ctx, `INSERT INTO paperboat.github_app_setups(state_hash,session_hash,expires_at) VALUES($1,$2,$3)`,
		credentials.Hash(state), credentials.Hash(session), s.now().Add(appSetupLifetime)); err != nil {
		return AppSetup{}, err
	}
	return AppSetup{URL: host + page + "?" + url.Values{"state": {state}}.Encode(), Manifest: string(manifest)}, nil
}

// FinishApp uses the state up, whatever comes after it, and stores the app GitHub made. No error holds the code or a secret.
func (s *Service) FinishApp(ctx context.Context, admin, session, state, code string) error {
	if !s.storedApp {
		return ErrAppFromFile
	}
	if session == "" || state == "" || len(state) > 512 || !appCode.MatchString(code) {
		return ErrAppInput
	}
	used, err := s.db.Pool().Exec(ctx, `DELETE FROM paperboat.github_app_setups WHERE state_hash=$1 AND session_hash=$2 AND expires_at>now()`, credentials.Hash(state), credentials.Hash(session))
	if err != nil {
		return err
	}
	if used.RowsAffected() != 1 {
		return ErrAppExpired
	}
	app, err := s.convertManifest(ctx, code)
	if err != nil {
		return err
	}
	if _, err = s.appTokens(strconv.FormatInt(app.ID, 10), app.PEM); err != nil {
		return ErrAppRefused
	}
	secret, err := secrets.Encrypt(s.cfg.Secrets.EncryptionKey, app.ClientSecret)
	if err != nil {
		return err
	}
	key, err := secrets.Encrypt(s.cfg.Secrets.EncryptionKey, app.PEM)
	if err != nil {
		return err
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		added, err := tx.Exec(ctx, `INSERT INTO github_app(app_id,slug,name,client_id,client_secret_ciphertext,private_key_ciphertext) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
			app.ID, app.Slug, app.Name, app.ClientID, secret, key)
		if err != nil {
			return err
		}
		if added.RowsAffected() != 1 {
			return ErrAppSecond
		}
		if err := s.tellAppChangeTx(ctx, tx, app.ID, true); err != nil {
			return err
		}
		return s.appEventTx(ctx, tx, admin, "github_app.connected", app.Slug)
	})
}

// RemoveApp forgets the app's credentials: from now on people and teams connect with an access token.
func (s *Service) RemoveApp(ctx context.Context, admin string) error {
	if !s.storedApp {
		return ErrAppFromFile
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var slug string
		var id int64
		err := tx.QueryRow(ctx, `DELETE FROM github_app RETURNING slug,app_id`).Scan(&slug, &id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAppNone
		}
		if err != nil {
			return err
		}
		if err := s.tellAppChangeTx(ctx, tx, id, false); err != nil {
			return err
		}
		if err := s.endAppConnectionsTx(ctx, tx); err != nil {
			return err
		}
		return s.appEventTx(ctx, tx, admin, "github_app.removed", slug)
	})
}

// removedAppToken stands where the sign-in through a removed app was: that works with no other app.
const removedAppToken = "app-removed"

// endAppConnectionsTx forgets every sign-in through the removed app and marks the teams' repositories connected through it,
// so that both ask to be connected again, also when the server gets another app first.
func (s *Service) endAppConnectionsTx(ctx context.Context, tx *db.Tx) error {
	if _, err := tx.Exec(ctx, `UPDATE team_config_repositories SET app_removed=true WHERE installation_id IS NOT NULL`); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT account_id,token_ciphertext FROM github_accounts ORDER BY account_id FOR UPDATE`)
	if err != nil {
		return err
	}
	type account struct {
		ID     int64
		Sealed []byte
	}
	accounts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[account])
	if err != nil {
		return err
	}
	removed, err := secrets.Encrypt(s.cfg.Secrets.EncryptionKey, removedAppToken)
	if err != nil {
		return err
	}
	ended := []int64{}
	for _, a := range accounts {
		if token, err := secrets.Decrypt(s.cfg.Secrets.EncryptionKey, a.Sealed); err == nil && !strings.HasPrefix(token, accessTokenPrefix) {
			ended = append(ended, a.ID)
		}
	}
	_, err = tx.Exec(ctx, `UPDATE github_accounts SET token_ciphertext=$2,refresh_token_ciphertext=NULL,expires_at=NULL,refresh_expires_at=NULL WHERE account_id=ANY($1)`, ended, removed)
	return err
}

func (s *Service) appEventTx(ctx context.Context, tx *db.Tx, admin, event, slug string) error {
	return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: admin, ActorType: audit.ActorAdmin, EventType: event, ResourceType: "github_app", ResourceID: slug})
}

type manifestApp struct {
	ID           int64  `json:"id"`
	Slug         string `json:"slug"`
	Name         string `json:"name"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	PEM          string `json:"pem"`
}

// convertManifest exchanges the code at the configured GitHub API. The code is in the address, so the cause of a failed
// request, which names that, is not passed on.
func (s *Service) convertManifest(ctx context.Context, code string) (app manifestApp, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.cfg.Providers.GitHub.BaseURL, "/")+"/app-manifests/"+code+"/conversions", nil)
	if err != nil {
		return app, ErrAppRefused
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	client := *s.webClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		return app, fmt.Errorf("%w: the request failed", ErrRepositoryAccessUnavailable)
	}
	defer response.Body.Close()
	if response.StatusCode >= http.StatusInternalServerError || response.StatusCode == http.StatusTooManyRequests {
		return app, fmt.Errorf("%w: github status %d", ErrRepositoryAccessUnavailable, response.StatusCode)
	}
	if response.StatusCode != http.StatusCreated {
		return app, fmt.Errorf("%w: github status %d", ErrAppRefused, response.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(response.Body, 256<<10)).Decode(&app) != nil || app.ID <= 0 || !appSlug.MatchString(app.Slug) ||
		app.Name == "" || len(app.Name) > 256 || app.ClientID == "" || len(app.ClientID) > 256 || app.ClientSecret == "" || app.PEM == "" {
		return manifestApp{}, fmt.Errorf("%w: its answer is not complete", ErrAppRefused)
	}
	return app, nil
}
