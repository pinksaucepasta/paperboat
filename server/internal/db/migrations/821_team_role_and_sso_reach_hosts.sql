-- +goose Up
-- A machine's signed document says what each team member may start on it, by the member's role and whether the team's
-- single sign-on lets them in. A changed role, a removed SSO exemption, a new owner and required SSO told the machine
-- nothing: a demoted admin kept direct access until the machine's next renewal, up to 25 minutes later.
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
CREATE TRIGGER teams_publish_owner_and_sso AFTER UPDATE OF owner_account, sso_required ON paperboat.teams FOR EACH ROW
 WHEN ((OLD.owner_account, OLD.sso_required) IS DISTINCT FROM (NEW.owner_account, NEW.sso_required))
 EXECUTE FUNCTION paperboat.publish_team_private_access_setting();

-- +goose Down
-- Forward only.
