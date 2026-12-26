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
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// NotifyTokenExpiry tells, in the bell and by mail, whoever connected something with an access token that ends within 14
// days, once per token. A team's is told to who connected it while they manage the team, else to its owner. The bell's
// row, which outlives the token, says that it was told.
func (s *Service) NotifyTokenExpiry(ctx context.Context) error {
	s, err := s.current(ctx)
	if err != nil || !s.cfg.GitHubTokens() {
		return err
	}
	rows, err := s.db.Pool().Query(ctx, `SELECT u.id,CASE WHEN u.email_verified THEN u.primary_email ELSE '' END,ending.name,ending.workspace,ending.expires_at,ending.key FROM (
 SELECT user_id,login AS name,'personal' AS workspace,expires_at,'github-token-ending:'||user_id||':'||account_id||':'||extract(epoch FROM expires_at)::bigint AS key
  FROM paperboat.github_accounts WHERE expires_at>now() AND expires_at<now()+interval '14 days' AND refresh_token_ciphertext IS NULL
 UNION ALL
 SELECT CASE WHEN m.active AND paperboat.team_role_allows(m.role,'settings.manage') THEN c.connected_by ELSE t.owner_account END,c.display_name,c.team_id,c.token_expires_at,
  'github-token-ending:'||c.team_id||':'||c.external_repository_id||':'||extract(epoch FROM c.token_expires_at)::bigint
  FROM paperboat.team_config_repositories c JOIN paperboat.teams t ON t.team_id=c.team_id AND t.deleted_at IS NULL
  LEFT JOIN paperboat.team_members m ON m.team_id=c.team_id AND m.account_id=c.connected_by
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
			if err := announcements.SystemNoticeTx(ctx, tx, announcements.AudienceUser, n.User, n.Key, title, body, link, &n.Ends); err != nil {
				return err
			}
			if n.Email == "" || !s.cfg.Mail.Enabled() {
				return nil
			}
			_, err := transactionalmail.EnqueueOnceTx(ctx, tx, n.Key, transactionalmail.Compose(s.cfg.Mail, n.Email, "Paperboat: "+title, transactionalmail.Content{
				Heading: "GitHub access token ends soon", Paragraphs: []string{body},
				Button: &transactionalmail.Button{Label: "Open Config sync", URL: strings.TrimRight(s.cfg.Mail.ConsoleOrigin, "/") + link},
				Why:    "You got this because config sync uses an access token that you or your team connected.",
			}))
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func cut(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}
