-- +goose Up
-- Adding, removing or deactivating N members of a team in one statement ran the row-level peer_network triggers (196)
-- N times, each publishing every machine of the team: a 10,000-member team's statement did 10,000 publishes of the
-- whole team's hosts and ran past the statement timeout under load (TestPostgresTeamAtTenThousandMembers, 57014). The
-- triggers now run once per statement over their transition tables and publish each changed team's hosts once, like
-- 193 (topic triggers) and 365 (peer policy). An update publishes only when active or membership_generation changed
-- (the column list and WHEN of the old trigger; PostgreSQL refuses a column list with transition tables).
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_team_members_peer_network() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE wanted text;
BEGIN
  -- Each trigger has only its own transition table, so the query naming the other one never runs.
  IF TG_OP = 'INSERT' THEN
    FOR wanted IN SELECT DISTINCT team_id FROM new_rows LOOP
      PERFORM paperboat.publish_team_hosts_peer_network(wanted);
    END LOOP;
  ELSE
    FOR wanted IN SELECT DISTINCT team_id FROM old_rows LOOP
      PERFORM paperboat.publish_team_hosts_peer_network(wanted);
    END LOOP;
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_team_members_peer_network_update() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE wanted text;
BEGIN
  FOR wanted IN
    SELECT team_id FROM (
      (SELECT team_id, account_id, active, membership_generation FROM new_rows
       EXCEPT SELECT team_id, account_id, active, membership_generation FROM old_rows)
      UNION
      (SELECT team_id, account_id, active, membership_generation FROM old_rows
       EXCEPT SELECT team_id, account_id, active, membership_generation FROM new_rows)) changed
    GROUP BY team_id
  LOOP
    PERFORM paperboat.publish_team_hosts_peer_network(wanted);
  END LOOP;
  RETURN NULL;
END $$;
-- +goose StatementEnd

DROP TRIGGER team_members_publish_peer_network_insert ON paperboat.team_members;
DROP TRIGGER team_members_publish_peer_network_update ON paperboat.team_members;
CREATE TRIGGER team_members_publish_peer_network_insert AFTER INSERT ON paperboat.team_members
    REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_members_peer_network();
CREATE TRIGGER team_members_publish_peer_network_delete AFTER DELETE ON paperboat.team_members
    REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_members_peer_network();
CREATE TRIGGER team_members_publish_peer_network_update AFTER UPDATE ON paperboat.team_members
    REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
    FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_team_members_peer_network_update();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER team_members_publish_peer_network_update ON paperboat.team_members;
DROP TRIGGER team_members_publish_peer_network_delete ON paperboat.team_members;
DROP TRIGGER team_members_publish_peer_network_insert ON paperboat.team_members;
CREATE TRIGGER team_members_publish_peer_network_insert
    AFTER INSERT OR DELETE ON paperboat.team_members
    FOR EACH ROW EXECUTE FUNCTION paperboat.publish_team_member_peer_network();
CREATE TRIGGER team_members_publish_peer_network_update
    AFTER UPDATE OF active, membership_generation ON paperboat.team_members
    FOR EACH ROW WHEN (old.active IS DISTINCT FROM new.active OR old.membership_generation IS DISTINCT FROM new.membership_generation)
    EXECUTE FUNCTION paperboat.publish_team_member_peer_network();
DROP FUNCTION paperboat.publish_team_members_peer_network_update();
DROP FUNCTION paperboat.publish_team_members_peer_network();
