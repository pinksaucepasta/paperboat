package github

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// NotifyTokenExpiry tells, in the bell and by mail, whoever connected something with an access token that ends within 14
// days, once per token. A team's is told to who connected it while they can manage the team, else to its owner and admins. The bell's
// row, which outlives the token, says that it was told.
func (s *Service) NotifyTokenExpiry(ctx context.Context) error {
	s, err := s.current(ctx)
	if err != nil || !s.cfg.GitHubTokens() {
		return err
	}
	rows, err := s.db.Pool().Query(ctx, `WITH managers AS (SELECT m.team_id,m.account_id FROM paperboat.team_members m JOIN paperboat.teams t USING(team_id) JOIN paperboat.users u ON u.id=m.account_id AND u.status='active'
  WHERE m.active AND (m.account_id=t.owner_account OR paperboat.team_role_allows(m.role,'settings.manage')))
 SELECT u.id,CASE WHEN u.email_verified THEN u.primary_email ELSE '' END,ending.name,ending.workspace,ending.expires_at,ending.key FROM (
 SELECT user_id,login AS name,'personal' AS workspace,expires_at,'github-token-ending:'||user_id||':'||account_id||':'||extract(epoch FROM expires_at)::bigint AS key
  FROM paperboat.github_accounts WHERE expires_at>now() AND expires_at<now()+interval '14 days' AND refresh_token_ciphertext IS NULL
 UNION ALL
 SELECT m.account_id,c.display_name,c.team_id,c.token_expires_at,
  'github-token-ending:'||c.team_id||':'||c.external_repository_id||':'||extract(epoch FROM c.token_expires_at)::bigint||':'||m.account_id
  FROM paperboat.team_config_repositories c JOIN paperboat.teams t ON t.team_id=c.team_id AND t.deleted_at IS NULL
  JOIN managers m ON m.team_id=c.team_id AND (m.account_id=c.connected_by OR NOT EXISTS(SELECT 1 FROM managers maker WHERE maker.team_id=c.team_id AND maker.account_id=c.connected_by))
  WHERE c.ended_at IS NULL AND c.token_expires_at>now() AND c.token_expires_at<now()+interval '14 days') ending
 JOIN paperboat.users u ON u.id=ending.user_id AND u.status='active'
 WHERE NOT EXISTS(SELECT 1 FROM paperboat.announcements a WHERE a.created_by=$1 AND a.idempotency_key=ending.key) ORDER BY ending.expires_at LIMIT 200`, announcements.SystemCreator)
	if err != nil {
		return err
	}
	type notice struct {
		User, Email, Name, Workspace string
		Ends                         time.Time
		Key                          string
	}
	notices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[notice])
	if err != nil {
		return err
	}
	for _, n := range notices {
		link := "/config?workspace=" + url.QueryEscape(n.Workspace)
		title := "GitHub access token ends on " + n.Ends.UTC().Format("2 January 2006")
		body := fmt.Sprintf("Config sync with %s stops then. Make a new token on GitHub and paste it under Config sync.", cut(n.Name, 120))
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			return s.tellTx(ctx, tx, n.User, n.Email, n.Key, title, body, link, n.Ends)
		}); err != nil {
			return err
		}
	}
	return nil
}

// tellAppChangeTx tells whoever connected something that the server's way to GitHub changed, so that no config sync stops
// silently: a person whose stored credential is of the other kind, and the owner and admins of a team whose one is.
func (s *Service) tellAppChangeTx(ctx context.Context, tx *db.Tx, appID int64, added bool) error {
	rows, err := tx.Query(ctx, `SELECT u.id,CASE WHEN u.email_verified THEN u.primary_email ELSE '' END,change.team,change.sealed FROM (
 SELECT user_id,'' AS team,token_ciphertext AS sealed FROM github_accounts
 UNION ALL
 SELECT DISTINCT m.account_id,m.team_id,NULL::bytea FROM team_config_repositories c JOIN teams t ON t.team_id=c.team_id AND t.deleted_at IS NULL
  JOIN team_members m ON m.team_id=c.team_id AND m.active
  WHERE CASE WHEN $1 THEN c.token_ciphertext IS NOT NULL OR c.app_removed ELSE c.installation_id IS NOT NULL END AND (m.account_id=t.owner_account OR team_role_allows(m.role,'settings.manage'))) change
 JOIN users u ON u.id=change.user_id AND u.status='active' ORDER BY u.id,change.team`, added)
	if err != nil {
		return err
	}
	type notice struct {
		User, Email, Team string
		Sealed            []byte
	}
	notices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[notice])
	if err != nil {
		return err
	}
	title, event := "This server now signs in to GitHub", "added"
	if !added {
		title, event = "This server now uses GitHub access tokens", "removed"
	}
	told := map[string]bool{}
	for _, n := range notices {
		workspace, body := "personal", "Your config sync waits until you connect GitHub again under Config sync. The files on your machines stay as they are."
		if n.Team != "" {
			workspace, body = n.Team, "Config sync with your team's repositories waits until an owner or admin connects them again under Config sync. The files on machines stay as they are."
		} else if token, err := secrets.Decrypt(s.cfg.Secrets.EncryptionKey, n.Sealed); err == nil && token != removedAppToken && strings.HasPrefix(token, accessTokenPrefix) != added {
			continue // never connected again since the last change, so this one makes it work again
		}
		key := fmt.Sprintf("github-app-%s:%d:%s:%s", event, appID, n.User, workspace)
		if told[key] { // a second account of the same person
			continue
		}
		told[key] = true
		if err := s.tellTx(ctx, tx, n.User, n.Email, key, title, body, "/config?workspace="+url.QueryEscape(workspace), s.now().AddDate(0, 0, 30)); err != nil {
			return err
		}
	}
	return nil
}

// tellTx puts a notice in the person's bell until ends, and mails it, once per key.
func (s *Service) tellTx(ctx context.Context, tx *db.Tx, user, email, key, title, body, link string, ends time.Time) error {
	if err := announcements.SystemNoticeTx(ctx, tx, announcements.AudienceUser, user, key, title, body, link, &ends); err != nil {
		return err
	}
	if email == "" || !s.cfg.Mail.Enabled() {
		return nil
	}
	_, err := transactionalmail.EnqueueOnceTx(ctx, tx, key, transactionalmail.Compose(s.cfg.Mail, email, "Paperboat: "+title, transactionalmail.Content{
		Heading: title, Paragraphs: []string{body},
		Button: &transactionalmail.Button{Label: "Open Config sync", URL: strings.TrimRight(s.cfg.Mail.ConsoleOrigin, "/") + link},
		Why:    "You got this because you or your team connected GitHub for config sync.",
	}))
	return err
}

func cut(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}
