-- +goose Up
-- An API token or a connected agent is let into a team that requires its company sign-in once, by its person right after such
-- a sign-in, and keeps that when the sign-in runs out (GitHub authorizes a token for an organization the same way). One from
-- before the team required it waits for that approval. Only requests made with the token or agent itself are judged so.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.api_tokens ADD COLUMN sso_approved_at timestamptz;
-- When its person approved the agent in the console: asked of accounts whose company could sign it in for them (mcpauth.waitsSQL).
ALTER TABLE paperboat.mcp_authorizations ADD COLUMN approved_at timestamptz;
-- Domains a SAML connection was ever active for. They stay: an agent connected through it must not come in once it is off again.
CREATE TABLE paperboat.saml_domains (domain text PRIMARY KEY);
-- What a team decided about an agent of one of its members: its person approved it, or an owner or admin removed it.
CREATE TABLE paperboat.team_agents (
 team_id text NOT NULL,
 consent_id text NOT NULL REFERENCES paperboat.mcp_authorizations(consent_id) ON DELETE CASCADE,
 account_id text NOT NULL,
 approved_at timestamptz,
 removed_at timestamptz,
 PRIMARY KEY (team_id, consent_id)
);
CREATE INDEX team_agents_consent ON paperboat.team_agents(consent_id);

-- +goose StatementBegin
-- The connection's own list, not team_sso_domains: another team may hold the domain there.
CREATE FUNCTION paperboat.record_saml_domains() RETURNS trigger
 LANGUAGE plpgsql SET search_path TO 'paperboat', 'pg_catalog' AS $$
BEGIN
 INSERT INTO saml_domains(domain) SELECT DISTINCT lower(d->>'domain') FROM jsonb_array_elements(NEW.domains) d
  WHERE d->>'state'='verified' ORDER BY 1 ON CONFLICT DO NOTHING;
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER record_saml_domains AFTER INSERT OR UPDATE OF domains, connections ON paperboat.team_identity_state
 FOR EACH ROW WHEN (NEW.connections @> '[{"state":"active"}]') EXECUTE FUNCTION paperboat.record_saml_domains();

-- A SAML connection can sign in as this person: it did, or their address was in one of its domains. A new address does not undo it.
ALTER TABLE paperboat.users ADD COLUMN saml_reaches boolean NOT NULL DEFAULT false;
-- +goose StatementBegin
CREATE FUNCTION paperboat.keep_saml_reach() RETURNS trigger
 LANGUAGE plpgsql SET search_path TO 'paperboat', 'pg_catalog' AS $$
BEGIN
 NEW.saml_reaches := NEW.saml_reaches OR EXISTS(SELECT 1 FROM saml_domains WHERE domain=split_part(lower(OLD.primary_email),'@',2));
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER keep_saml_reach BEFORE UPDATE OF primary_email ON paperboat.users
 FOR EACH ROW WHEN (OLD.primary_email IS DISTINCT FROM NEW.primary_email) EXECUTE FUNCTION paperboat.keep_saml_reach();

-- +goose StatementBegin
-- Whether account signed in at the company of a team that requires it, not longer ago than the team allows.
CREATE FUNCTION paperboat.team_signed_in(team text, account text) RETURNS boolean
 LANGUAGE sql STABLE SET search_path TO 'paperboat', 'pg_catalog' AS $$
 SELECT EXISTS(SELECT 1 FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.account_id=account AND m.active
  WHERE t.team_id=team AND t.sso_required AND m.sso_verified_at > now() - make_interval(secs => t.sso_session_seconds))
$$;
-- +goose StatementEnd
-- +goose StatementBegin
-- 590's, and for a request of a token or an agent (paperboat.credential, "<account> <id>", set by package db) its own approval
-- instead of its person's sign-in.
CREATE OR REPLACE FUNCTION paperboat.team_member_sso_ok(team text, account text)
 RETURNS boolean
 LANGUAGE plpgsql
 STABLE
 SET search_path TO 'paperboat', 'pg_catalog'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
#variable_conflict use_column
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); used text;
BEGIN
 IF split_part(asked, ' ', 1) IS DISTINCT FROM account THEN
  RETURN (SELECT coalesce((SELECT NOT t.sso_required OR t.owner_account=account OR m.sso_exempt
    OR m.sso_verified_at > now() - make_interval(secs => t.sso_session_seconds)
   FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.account_id=account AND m.active
   WHERE t.team_id=team), false));
 END IF;
 used := split_part(asked, ' ', 2);
 RETURN (SELECT coalesce((SELECT NOT EXISTS(SELECT 1 FROM team_agents a WHERE a.team_id=team AND a.consent_id=used AND a.removed_at IS NOT NULL)
   AND (NOT t.sso_required OR t.owner_account=account OR m.sso_exempt
    OR EXISTS(SELECT 1 FROM api_tokens k WHERE k.id=used AND k.team_id=team AND k.account_id=account AND k.sso_approved_at IS NOT NULL)
    OR EXISTS(SELECT 1 FROM team_agents a WHERE a.team_id=team AND a.consent_id=used AND a.account_id=account AND a.approved_at IS NOT NULL))
  FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.account_id=account AND m.active
  WHERE t.team_id=team), false));
END
$function$;
-- +goose StatementEnd

-- A machine, or a change of the rules, looks at the open connections of many logins at once. Each is judged as the login
-- that opened it: one made from an API token by that token, whoever asks.
-- +goose StatementBegin
CREATE FUNCTION paperboat.login_credential(login text) RETURNS text
 LANGUAGE sql STABLE SET search_path TO 'paperboat', 'pg_catalog' AS $$
 SELECT coalesce((SELECT c.user_id || ' ' || c.api_token_id FROM cli_client_sessions c WHERE c.id=login), '')
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.login_team_machine_capability_allowed(login text, actor text, team text, machine text, capability text) RETURNS boolean
 LANGUAGE plpgsql STABLE SET search_path TO 'paperboat', 'pg_catalog' SET plan_cache_mode TO 'force_generic_plan' AS $$
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); opened text := login_credential(login); allowed boolean;
BEGIN
 IF opened=asked THEN RETURN team_machine_capability_allowed(actor, team, machine, capability); END IF;
 PERFORM set_config('paperboat.credential', opened, true);
 allowed := team_machine_capability_allowed(actor, team, machine, capability);
 PERFORM set_config('paperboat.credential', asked, true);
 RETURN allowed;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.login_terminal_session_role(login text, actor text, session text) RETURNS text
 LANGUAGE plpgsql STABLE SET search_path TO 'paperboat', 'pg_catalog' SET plan_cache_mode TO 'force_generic_plan' AS $$
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); opened text := login_credential(login); role text;
BEGIN
 IF opened=asked THEN RETURN terminal_session_role(actor, session); END IF;
 PERFORM set_config('paperboat.credential', opened, true);
 role := terminal_session_role(actor, session);
 PERFORM set_config('paperboat.credential', asked, true);
 RETURN role;
END $$;
-- +goose StatementEnd
ALTER FUNCTION paperboat.machine_service_session_allowed(text) RENAME TO machine_service_session_stands;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.machine_service_session_allowed(session text) RETURNS boolean
 LANGUAGE plpgsql STABLE SET search_path TO 'paperboat', 'pg_catalog' SET plan_cache_mode TO 'force_generic_plan' AS $$
DECLARE asked text := coalesce(current_setting('paperboat.credential', true), ''); allowed boolean;
 opened text := coalesce((SELECT login_credential(a.cli_client_session_id) FROM user_machine_access_sessions a WHERE a.id=session), '');
BEGIN
 IF opened=asked THEN RETURN machine_service_session_stands(session); END IF;
 PERFORM set_config('paperboat.credential', opened, true);
 allowed := machine_service_session_stands(session);
 PERFORM set_config('paperboat.credential', asked, true);
 RETURN allowed;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
-- 1193's peer_network_access_sessions and 701's two revoke functions, unchanged but for asking as the login of each session.
DO $do$
DECLARE name text; before text; after text;
BEGIN
 FOREACH name IN ARRAY ARRAY['peer_network_access_sessions(text,text,timestamptz,text[])', 'revoke_invalid_team_machine_access()', 'revoke_invalid_team_machine_access_bindings()'] LOOP
  before := pg_get_functiondef(('paperboat.' || name)::regprocedure);
  after := replace(before, 'team_machine_capability_allowed(a.user_id,', 'login_team_machine_capability_allowed(a.cli_client_session_id,a.user_id,');
  IF after = before THEN RAISE EXCEPTION '% does not ask team_machine_capability_allowed', name; END IF;
  before := after;
  after := replace(before, 'terminal_session_role(a.user_id,', 'login_terminal_session_role(a.cli_client_session_id,a.user_id,');
  IF after = before THEN RAISE EXCEPTION '% does not ask terminal_session_role', name; END IF;
  EXECUTE after;
 END LOOP;
END $do$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
