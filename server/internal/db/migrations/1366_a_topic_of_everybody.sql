-- +goose Up
-- A change of the installation's private domain wrote one row and one notification per account, 100,000 of each in one
-- statement. A topic can now move for everybody at once, as it does for a team (817): the team '' is everybody, in
-- team_topic_base and team_topic_bumps, and its notification is 'team:'. No team has that id, and nobody leaves it.
SET LOCAL lock_timeout = '5s';
CREATE OR REPLACE VIEW paperboat.account_topic_generations AS
 SELECT account_id, topic, sum(generation)::bigint AS generation FROM (
  SELECT account_id, topic, generation FROM paperboat.account_topic_base
  UNION ALL
  SELECT account_id, topic, amount FROM paperboat.account_topic_bumps
  UNION ALL
  SELECT m.account_id, t.topic, t.generation FROM paperboat.team_members m JOIN paperboat.team_topic_base t ON t.team_id = m.team_id WHERE m.active
  UNION ALL
  SELECT m.account_id, t.topic, 1::bigint FROM paperboat.team_members m JOIN paperboat.team_topic_bumps t ON t.team_id = m.team_id WHERE m.active
  UNION ALL
  SELECT u.id, t.topic, t.generation FROM paperboat.users u CROSS JOIN paperboat.team_topic_base t WHERE t.team_id = ''
  UNION ALL
  SELECT u.id, t.topic, 1::bigint FROM paperboat.users u CROSS JOIN paperboat.team_topic_bumps t WHERE t.team_id = '') parts
 GROUP BY account_id, topic;
-- +goose StatementBegin
-- 817's, with the key of everybody among the teams.
CREATE OR REPLACE FUNCTION paperboat.waited_topics(machine text, account text) RETURNS TABLE (name text, total bigint)
    LANGUAGE plpgsql STABLE SET plan_cache_mode TO 'force_generic_plan' AS $$
BEGIN
  RETURN QUERY SELECT g.topic, sum(g.generation)::bigint FROM (
    SELECT m.topic, m.generation FROM paperboat.machine_topic_generations m WHERE m.machine_id = machine
    UNION ALL SELECT a.topic, a.generation FROM paperboat.account_topic_generations a WHERE a.account_id = account
    UNION ALL SELECT 'team:', 0
    UNION ALL SELECT 'team:' || t.team_id, 0 FROM paperboat.team_members t WHERE t.account_id = account AND t.active) g GROUP BY g.topic;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_private_domain() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    d paperboat.workspace_domains := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
BEGIN
    IF d.account_id IS NULL THEN
        INSERT INTO paperboat.team_topic_bumps(team_id, topic) VALUES ('', 'machine_access');
        PERFORM pg_notify('machine_events', 'team:');
    ELSIF d.owner_team_id IS NULL THEN
        PERFORM paperboat.publish_account_topic(ARRAY[d.account_id], 'machine_access');
    ELSE
        PERFORM paperboat.publish_team_topics(ARRAY[d.owner_team_id], ARRAY['machine_access']);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
