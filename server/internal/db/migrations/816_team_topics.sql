-- +goose Up
-- A change to a team told every member and machine of it one at a time: at 9,999 members one policy save wrote 30,000
-- topic bumps and named 10,000 peer policy keys nine times over, 1.4 s under the team's lock. Now it names the team:
--  * team_topic_bumps/team_topic_base: a topic moved for every member at once, one row and the notification "team:<id>".
--    An account's generation (the view account_topic_generations) is its own rows plus those of the teams it is in;
--    who leaves a team keeps its share as an own row (publish_team_memberships), so a generation only grows. A server
--    waits on the keys of the account's teams too (machineevents).
--  * "policy:team:<id>": every peer document carries the teams of the accounts and machines it was built from
--    (peersessions teamKeys). A write that ties an account or a machine to a team, or unties it, names that account
--    or machine as well: the document built before it does not know the team.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.team_topic_base (
    team_id text NOT NULL REFERENCES paperboat.teams(team_id) ON DELETE CASCADE,
    topic text NOT NULL,
    generation bigint NOT NULL,
    PRIMARY KEY (team_id, topic)
);
-- Appended, never updated, for the reason account_topic_bumps is (450): publishers of one team must not conflict.
CREATE TABLE paperboat.team_topic_bumps (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    team_id text NOT NULL REFERENCES paperboat.teams(team_id) ON DELETE CASCADE,
    topic text NOT NULL
);
-- small-table: created above, so empty while the index is built.
CREATE INDEX team_topic_bumps_team ON paperboat.team_topic_bumps (team_id, topic);

ALTER TABLE paperboat.account_topic_bumps ADD COLUMN amount bigint NOT NULL DEFAULT 1;

CREATE OR REPLACE VIEW paperboat.account_topic_generations AS
 SELECT account_id, topic, sum(generation)::bigint AS generation FROM (
  SELECT account_id, topic, generation FROM paperboat.account_topic_base
  UNION ALL
  SELECT account_id, topic, amount FROM paperboat.account_topic_bumps
  UNION ALL
  SELECT m.account_id, t.topic, t.generation FROM paperboat.team_members m JOIN paperboat.team_topic_base t ON t.team_id = m.team_id WHERE m.active
  UNION ALL
  SELECT m.account_id, t.topic, 1::bigint FROM paperboat.team_members m JOIN paperboat.team_topic_bumps t ON t.team_id = m.team_id WHERE m.active) parts
 GROUP BY account_id, topic;

-- The two reads of the view that every wait and every configuration request runs. In a function a connection keeps their
-- plan: the server's own statements are planned on each call, which took most of their time.
-- +goose StatementBegin
-- Every topic's generation for a machine of account, and "team:<id>" for each team the account is in.
CREATE FUNCTION paperboat.waited_topics(machine text, account text) RETURNS TABLE (name text, total bigint)
    LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
  RETURN QUERY SELECT g.topic, sum(g.generation)::bigint FROM (
    SELECT m.topic, m.generation FROM paperboat.machine_topic_generations m WHERE m.machine_id = machine
    UNION ALL SELECT a.topic, a.generation FROM paperboat.account_topic_generations a WHERE a.account_id = account
    UNION ALL SELECT 'team:' || t.team_id, 0 FROM paperboat.team_members t WHERE t.account_id = account AND t.active) g GROUP BY g.topic;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
-- The accounts' change signal (peersessions meshSignal).
CREATE FUNCTION paperboat.peer_mesh_signal(accounts text[]) RETURNS bigint
    LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
  RETURN hashtextextended(
   coalesce((SELECT string_agg(g.account_id || ' ' || g.topic || ' ' || g.generation, ',' ORDER BY g.account_id, g.topic)
     FROM paperboat.account_topic_generations g WHERE g.account_id = ANY (accounts) AND g.topic IN ('peer_network', 'inventory')), '')
   || '|' || coalesce((SELECT string_agg(n.endpoint_id || ' ' || n.relay_revocation_generation, ',' ORDER BY n.user_id, n.endpoint_id)
     FROM paperboat.peer_network_identities n WHERE n.user_id = ANY (accounts)), ''), 0);
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_team_topics(teams text[], topics text[]) RETURNS void
    LANGUAGE sql AS $$
 WITH bumped AS (
  INSERT INTO paperboat.team_topic_bumps(team_id, topic)
  SELECT t.team_id, topic FROM paperboat.teams t CROSS JOIN unnest(topics) topic WHERE t.team_id = ANY (teams)
  RETURNING team_id, topic)
 SELECT pg_notify('machine_events', 'team:' || team_id),
  CASE WHEN paperboat.topic_invalidates_peer_policy(topic) THEN pg_notify('machine_events', 'policy:team:' || team_id) END
 FROM bumped;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
-- accounts[i] leaves teams[i]: its generations keep what the team's topics gave them. The 1,000 more cover publishers of
-- the team that commit between this statement and this transaction's commit, which a waiting client may have seen.
CREATE FUNCTION paperboat.keep_team_topics(teams text[], accounts text[]) RETURNS void LANGUAGE sql AS $$
 INSERT INTO paperboat.account_topic_bumps(account_id, topic, amount)
 SELECT u.id, t.topic, sum(t.n) + 1000 FROM unnest(teams, accounts) gone(team_id, account_id)
  JOIN paperboat.users u ON u.id = gone.account_id
  JOIN (SELECT team_id, topic, generation AS n FROM paperboat.team_topic_base
        UNION ALL SELECT team_id, topic, 1 FROM paperboat.team_topic_bumps) t ON t.team_id = gone.team_id
 GROUP BY u.id, t.topic;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
-- Both kinds of bumps, one bounded batch of each; every topic's total is unchanged.
CREATE OR REPLACE FUNCTION paperboat.fold_account_topic_bumps(batch integer) RETURNS bigint
    LANGUAGE sql AS $$
 WITH moved AS (
  DELETE FROM paperboat.account_topic_bumps WHERE id IN (SELECT id FROM paperboat.account_topic_bumps ORDER BY id LIMIT batch)
  RETURNING account_id, topic, amount),
 counts AS (SELECT account_id, topic, sum(amount) AS n, count(*) AS bumps FROM moved GROUP BY account_id, topic),
 folded AS (
  INSERT INTO paperboat.account_topic_base(account_id, topic, generation, updated_at)
  SELECT account_id, topic, n, now() FROM counts
  ON CONFLICT (account_id, topic) DO UPDATE SET generation = paperboat.account_topic_base.generation + EXCLUDED.generation, updated_at = now()),
 moved_teams AS (
  DELETE FROM paperboat.team_topic_bumps WHERE id IN (SELECT id FROM paperboat.team_topic_bumps ORDER BY id LIMIT batch)
  RETURNING team_id, topic),
 team_counts AS (SELECT team_id, topic, count(*) AS n FROM moved_teams GROUP BY team_id, topic),
 folded_teams AS (
  INSERT INTO paperboat.team_topic_base(team_id, topic, generation)
  SELECT team_id, topic, n FROM team_counts
  ON CONFLICT (team_id, topic) DO UPDATE SET generation = paperboat.team_topic_base.generation + EXCLUDED.generation)
 SELECT greatest((SELECT sum(bumps) FROM counts), (SELECT sum(n) FROM team_counts), 0)::bigint;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_memberships() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE changed text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    changed := ARRAY(SELECT DISTINCT account_id FROM new_members);
  ELSIF TG_OP = 'DELETE' THEN
    changed := ARRAY(SELECT DISTINCT account_id FROM old_members);
    PERFORM paperboat.keep_team_topics(array_agg(team_id), array_agg(account_id)) FROM old_members WHERE active;
  ELSE
    changed := ARRAY(SELECT DISTINCT c.account_id FROM (
      SELECT team_id, account_id, active, role FROM new_members
      EXCEPT SELECT team_id, account_id, active, role FROM old_members) c);
    PERFORM paperboat.keep_team_topics(array_agg(gone.team_id), array_agg(gone.account_id)) FROM (
      SELECT team_id, account_id FROM old_members WHERE active
      EXCEPT SELECT team_id, account_id FROM new_members WHERE active) gone;
  END IF;
  PERFORM paperboat.publish_account_topic(changed, 'inventory');
  PERFORM paperboat.publish_account_topic(changed, 'machine_access');
  IF TG_OP <> 'INSERT' THEN
    PERFORM paperboat.publish_machine_topic(ARRAY(SELECT DISTINCT h.machine_id FROM paperboat.managed_ssh_certificate_holders h
      WHERE h.user_id = ANY(changed)), 'machine_access');
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_members_inventory(wanted_team text) RETURNS void
    LANGUAGE sql AS $$
 SELECT paperboat.publish_team_topics(ARRAY[wanted_team], ARRAY['inventory', 'machine_access', 'machine_services']);
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_binding_members() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  changed_teams text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    changed_teams := ARRAY(SELECT DISTINCT team_id FROM new_bindings WHERE resource_kind = 'machine');
  ELSIF TG_OP = 'DELETE' THEN
    changed_teams := ARRAY(SELECT DISTINCT team_id FROM old_bindings WHERE resource_kind = 'machine');
  ELSE
    changed_teams := ARRAY(SELECT DISTINCT c.team_id FROM (
      SELECT team_id, resource_kind, resource_id, active, generation FROM new_bindings WHERE resource_kind = 'machine'
      EXCEPT SELECT team_id, resource_kind, resource_id, active, generation FROM old_bindings WHERE resource_kind = 'machine') c);
  END IF;
  PERFORM paperboat.publish_team_topics(changed_teams, ARRAY['inventory', 'machine_access']);
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_suspension_members() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_team_topics(ARRAY(SELECT c.team_id FROM (
      SELECT team_id, suspended, deleted_at FROM new_teams EXCEPT SELECT team_id, suspended, deleted_at FROM old_teams) c),
    ARRAY['inventory', 'machine_access']);
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_inventory_inserted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT DISTINCT user_id FROM inserted), 'inventory');
  PERFORM paperboat.publish_team_topics(ARRAY(SELECT DISTINCT owner_team_id FROM inserted WHERE owner_team_id IS NOT NULL), ARRAY['inventory']);
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
-- Moves topic for everyone who sees one of the machines (machines_audience_accounts): a team whose members all do, as
-- those of the machine's own team, is told as a team, everyone else by account.
CREATE FUNCTION paperboat.publish_machines_audience(wanted text[], wanted_topic text) RETURNS void
    LANGUAGE plpgsql SET plan_cache_mode TO 'force_generic_plan' AS $$
DECLARE
  whole text[] := ARRAY(SELECT DISTINCT owner_team_id FROM paperboat.user_machines WHERE id = ANY (wanted) AND owner_team_id IS NOT NULL);
  sharing text[] := ARRAY(SELECT DISTINCT team_id FROM paperboat.team_resource_bindings
    WHERE resource_kind = 'machine' AND resource_id = ANY (wanted) AND active AND team_id <> ALL (whole));
  rest text[] := wanted; -- the machines whose audience is not just their own team
  audience text[];
BEGIN
  IF cardinality(whole) > 0 THEN
    rest := ARRAY(SELECT id FROM paperboat.user_machines WHERE id = ANY (wanted) AND owner_team_id IS NULL
      UNION SELECT resource_id FROM paperboat.team_resource_bindings
       WHERE resource_kind = 'machine' AND resource_id = ANY (wanted) AND active AND team_id = ANY (sharing));
  END IF;
  IF cardinality(rest) > 0 THEN
    audience := paperboat.machines_audience_accounts(rest);
    IF cardinality(sharing) > 0 THEN
      whole := whole || ARRAY(SELECT t FROM unnest(sharing) t WHERE NOT EXISTS (
        SELECT account_id FROM paperboat.team_members WHERE team_id = t AND active EXCEPT SELECT unnest(audience)));
    END IF;
    IF cardinality(whole) > 0 THEN
      audience := ARRAY(SELECT unnest(audience) EXCEPT SELECT account_id FROM paperboat.team_members WHERE team_id = ANY (whole) AND active);
    END IF;
    PERFORM paperboat.publish_account_topic(audience, wanted_topic);
  END IF;
  IF cardinality(whole) > 0 THEN
    PERFORM paperboat.publish_team_topics(whole, ARRAY[wanted_topic]);
  END IF;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_inventory() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.id], 'inventory');
  RETURN NEW;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_mesh_membership() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.id], 'peer_network');
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_access_grant() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY[NEW.machine_id], 'machine_access');
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.machine_id], 'inventory');
  RETURN NEW;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_ssh_host_key_set() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_machines_audience(ARRAY[NEW.user_machine_id], 'inventory');
  RETURN NEW;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_peer_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.machine_id IS NOT NULL THEN
    PERFORM paperboat.publish_machines_audience(ARRAY[NEW.machine_id], 'peer_network');
  ELSE
    PERFORM paperboat.publish_account_topic(ARRAY[NEW.user_id], 'peer_network');
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
-- 813's, telling whole teams as teams.
CREATE OR REPLACE FUNCTION paperboat.advance_peer_network_for_identities() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  users text[];
  ids text[];
  machines text[];
BEGIN
  SELECT array_agg(c.user_id), array_agg(c.endpoint_id), array_agg(c.machine_id) FILTER (WHERE c.machine_id IS NOT NULL)
  INTO users, ids, machines FROM (
    SELECT user_id, endpoint_id, machine_id, wireguard_public_key, disco_public_key, key_generation, quic_certificate_fingerprint, virtual_address, revoked_at FROM new_rows
    EXCEPT SELECT user_id, endpoint_id, machine_id, wireguard_public_key, disco_public_key, key_generation, quic_certificate_fingerprint, virtual_address, revoked_at FROM old_rows) c;
  IF ids IS NULL THEN RETURN NULL; END IF;
  PERFORM paperboat.advance_peer_network_identities(users, ids, false);
  PERFORM paperboat.publish_machines_audience(machines, 'peer_network');
  PERFORM paperboat.publish_account_topic(ARRAY(SELECT DISTINCT user_id FROM new_rows WHERE machine_id IS NULL AND endpoint_id = ANY (ids)), 'peer_network');
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_services_changed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  changed_machines text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    changed_machines := ARRAY(SELECT DISTINCT machine_id FROM new_snapshots);
  ELSE
    changed_machines := ARRAY(SELECT DISTINCT c.machine_id FROM (
      SELECT machine_id, services, udp_services FROM new_snapshots EXCEPT SELECT machine_id, services, udp_services FROM old_snapshots) c);
  END IF;
  IF cardinality(changed_machines) > 0 THEN
    PERFORM paperboat.publish_machines_audience(changed_machines, 'machine_services');
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.peer_policy_team_keys(teams text[]) RETURNS text[] LANGUAGE sql IMMUTABLE AS $$
 SELECT coalesce(array_agg(DISTINCT 'team:' || t), '{}'::text[]) FROM unnest(teams) t WHERE t IS NOT NULL
$$;
-- +goose StatementEnd
-- +goose StatementBegin
-- The machines of a write to team_resource_bindings and their owners.
CREATE FUNCTION paperboat.peer_policy_machine_keys(machines text[]) RETURNS text[] LANGUAGE sql STABLE AS $$
 SELECT machines || ARRAY(SELECT DISTINCT 'account:' || m.user_id FROM paperboat.user_machines m WHERE m.id = ANY (machines))
$$;
-- +goose StatementEnd
-- +goose StatementBegin
-- team_members (insert and delete; updates have their own trigger), team_resource_grants and team_terminal_session_grants.
CREATE OR REPLACE FUNCTION paperboat.publish_peer_policy_teams() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE keys text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    keys := paperboat.peer_policy_team_keys(ARRAY(SELECT DISTINCT team_id FROM new_rows));
    IF TG_TABLE_NAME = 'team_members' THEN
      keys := keys || ARRAY(SELECT DISTINCT 'account:' || account_id FROM new_rows);
    END IF;
  ELSIF TG_OP = 'DELETE' THEN
    keys := paperboat.peer_policy_team_keys(ARRAY(SELECT DISTINCT team_id FROM old_rows));
    IF TG_TABLE_NAME = 'team_members' THEN
      keys := keys || ARRAY(SELECT DISTINCT 'account:' || account_id FROM old_rows);
    END IF;
  ELSE
    keys := paperboat.peer_policy_team_keys(ARRAY(SELECT team_id FROM new_rows UNION SELECT team_id FROM old_rows));
  END IF;
  PERFORM paperboat.publish_peer_policy(keys);
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_peer_policy_bindings() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE teams text[]; machines text[];
BEGIN
  IF TG_OP = 'INSERT' THEN
    SELECT array_agg(DISTINCT team_id), array_agg(DISTINCT resource_id) FILTER (WHERE resource_kind = 'machine') INTO teams, machines FROM new_rows;
  ELSIF TG_OP = 'DELETE' THEN
    SELECT array_agg(DISTINCT team_id), array_agg(DISTINCT resource_id) FILTER (WHERE resource_kind = 'machine') INTO teams, machines FROM old_rows;
  ELSE
    SELECT array_agg(DISTINCT team_id), array_agg(DISTINCT resource_id) FILTER (WHERE resource_kind = 'machine') INTO teams, machines
    FROM (SELECT team_id, resource_kind, resource_id FROM new_rows UNION SELECT team_id, resource_kind, resource_id FROM old_rows) changed;
  END IF;
  PERFORM paperboat.publish_peer_policy(paperboat.peer_policy_team_keys(teams) || paperboat.peer_policy_machine_keys(coalesce(machines, '{}')));
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE OR REPLACE TRIGGER peer_policy_insert AFTER INSERT ON paperboat.team_resource_bindings REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_bindings();
CREATE OR REPLACE TRIGGER peer_policy_update AFTER UPDATE ON paperboat.team_resource_bindings REFERENCING NEW TABLE AS new_rows OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_bindings();
CREATE OR REPLACE TRIGGER peer_policy_delete AFTER DELETE ON paperboat.team_resource_bindings REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_peer_policy_bindings();

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION '816 is forward-only: a server that names teams needs it'; END $$;
-- +goose StatementEnd
