-- +goose Up
-- A machine's signed document says what each team member may start on it, by the member's role and whether the team's
-- single sign-on lets them in. A changed role, a removed SSO exemption, a new owner, required SSO and a shorter SSO session
-- told the machine nothing: a demoted admin kept direct access until the machine's next renewal, up to 25 minutes later.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
-- 537's, with role and sso_exempt.
CREATE OR REPLACE FUNCTION paperboat.publish_team_members_peer_network_update() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE wanted text;
BEGIN
  FOR wanted IN
    SELECT team_id FROM (
      (SELECT team_id, account_id, active, membership_generation, role, sso_exempt FROM new_rows
       EXCEPT SELECT team_id, account_id, active, membership_generation, role, sso_exempt FROM old_rows)
      UNION
      (SELECT team_id, account_id, active, membership_generation, role, sso_exempt FROM old_rows
       EXCEPT SELECT team_id, account_id, active, membership_generation, role, sso_exempt FROM new_rows)) changed
    GROUP BY team_id
  LOOP
    PERFORM paperboat.publish_team_hosts_peer_network(wanted);
  END LOOP;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
-- 365's, with sso_exempt: without it the machine asked again and got the server's cached document.
CREATE OR REPLACE FUNCTION paperboat.publish_peer_policy_team_members() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE teams text[]; accounts text[];
BEGIN
  -- Changed rows: each side's versions the other side lacks (team_id or account_id may change too).
  SELECT array_agg(DISTINCT team_id), array_agg(DISTINCT 'account:' || account_id) INTO teams, accounts FROM (
    (SELECT team_id, account_id, active, role, membership_generation, sso_exempt FROM new_rows
     EXCEPT SELECT team_id, account_id, active, role, membership_generation, sso_exempt FROM old_rows)
    UNION
    (SELECT team_id, account_id, active, role, membership_generation, sso_exempt FROM old_rows
     EXCEPT SELECT team_id, account_id, active, role, membership_generation, sso_exempt FROM new_rows)) changed;
  IF teams IS NOT NULL THEN
    PERFORM paperboat.publish_peer_policy(paperboat.peer_policy_team_keys(teams) || accounts);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- The server's cached documents follow a team row by its generation, which every SSO change raises (339).
CREATE TRIGGER teams_publish_owner_and_sso AFTER UPDATE OF owner_account, sso_required, sso_session_seconds ON paperboat.teams FOR EACH ROW
 WHEN ((OLD.owner_account, OLD.sso_required, OLD.sso_session_seconds) IS DISTINCT FROM (NEW.owner_account, NEW.sso_required, NEW.sso_session_seconds))
 EXECUTE FUNCTION paperboat.publish_team_private_access_setting();

-- +goose StatementBegin
-- 129's. A sign-in that ends a refusal tells the team's machines and the member's own endpoints, or the document made
-- while the member was refused went on refusing them; a repeated sign-in changes nothing and tells nobody.
CREATE OR REPLACE FUNCTION paperboat.record_team_sso_signin(organization text, account text, email text) RETURNS SETOF text
 LANGUAGE plpgsql SET search_path TO 'paperboat', 'pg_catalog' AS $$
DECLARE refused text[] := ARRAY(SELECT t.team_id FROM teams t JOIN team_members m ON m.team_id=t.team_id
  WHERE t.workos_organization_id=organization AND t.deleted_at IS NULL AND m.account_id=account AND m.active
   AND NOT team_member_sso_ok(t.team_id, account));
BEGIN
 INSERT INTO team_jit_requests(team_id, account_id)
 SELECT t.team_id, account FROM teams t JOIN team_sso_domains d ON d.team_id=t.team_id
 WHERE t.workos_organization_id=organization AND t.sso_jit AND t.deleted_at IS NULL
  AND d.domain=lower(split_part(email, '@', 2))
  AND NOT EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=t.team_id AND m.account_id=account AND m.active)
 ON CONFLICT DO NOTHING;
 RETURN QUERY UPDATE team_members m SET sso_verified_at=now() FROM teams t
  WHERE t.workos_organization_id=organization AND t.deleted_at IS NULL AND m.team_id=t.team_id
   AND m.account_id=account AND m.active
  RETURNING m.team_id;
 IF cardinality(refused) > 0 THEN
  PERFORM publish_team_hosts_peer_network(t) FROM unnest(refused) t;
  PERFORM publish_account_topic(ARRAY[account], 'peer_network');
 END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
