-- +goose Up
-- A login's relay grant pairs with a team's machines for up to 12 hours, also when the team is deleted or suspended, or
-- its plan or the single sign-on that let the login in runs out, before that. The login's row now names the teams its grants depend on, and
-- the relays refuse those grants once one of the teams is lost (controlplane relayFloor). Nothing is written when it
-- happens: a plan and a sign-in run out without a write, and fencing every member's logins in the transaction that suspends a large
-- team lost all its retries to the logins' own renewals.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.peer_network_identities ADD COLUMN relay_teams text[] NOT NULL DEFAULT '{}';

-- Whether one of the teams held no longer lets this login in; a sign-in or a paid period that ran out counts only after
-- grace. Otherwise it asks what team_paid_entitled and team_member_sso_ok ask, but the session of an API token or recipe has no sign-in to ask for.
-- +goose StatementBegin
CREATE FUNCTION paperboat.relay_team_lost(login_account text, login text, held text[], grace interval) RETURNS boolean
    LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
  RETURN EXISTS(SELECT 1 FROM unnest(held) h(team_id) LEFT JOIN paperboat.teams t ON t.team_id = h.team_id
     LEFT JOIN paperboat.team_members m ON m.team_id = h.team_id AND m.account_id = login_account AND m.active
    WHERE t.team_id IS NULL OR t.deleted_at IS NOT NULL OR t.suspended OR m.account_id IS NULL
     OR NOT EXISTS(SELECT 1 FROM paperboat.billing_workspaces w WHERE w.team_id = h.team_id AND w.user_id IS NULL
        AND w.period_start <= now() AND paperboat.billing_workspace_paid_until(w) > now() - grace)
      AND NOT paperboat.team_paid_entitled(h.team_id)
     OR t.sso_required AND t.owner_account <> login_account AND NOT m.sso_exempt
      AND (m.sso_verified_at > now() - make_interval(secs => t.sso_session_seconds) - grace) IS NOT TRUE
      AND NOT EXISTS(SELECT 1 FROM paperboat.cli_client_sessions s WHERE s.id = login AND (s.api_token_id IS NOT NULL OR s.recipe_id IS NOT NULL)));
END $$;
-- +goose StatementEnd

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP FUNCTION paperboat.relay_team_lost(text, text, text[], interval);
ALTER TABLE paperboat.peer_network_identities DROP COLUMN relay_teams;
