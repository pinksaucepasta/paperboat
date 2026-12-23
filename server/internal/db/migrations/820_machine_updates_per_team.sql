-- +goose Up
-- A machine's update state was told once per member of its team. It now goes through publish_machines_audience (817) as
-- the other machine events do. Only an open console listens (741), so its key keeps the 'app:' prefix, also for a team,
-- and it changes nobody's access. The functions are those of 453, 817 and 794 with this topic more.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.topic_invalidates_peer_policy(topic text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
 SELECT topic NOT IN ('private_routes', 'previews', 'machine_services', 'lan_requests', 'presence', 'machine_updates');
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_account_topic(account_ids text[], wanted_topic text) RETURNS void
    LANGUAGE sql AS $$
 WITH bumped AS (
  INSERT INTO paperboat.account_topic_bumps(account_id, topic)
  SELECT u.id, wanted_topic FROM paperboat.users u WHERE u.id = ANY (account_ids)
  RETURNING account_id)
 SELECT pg_notify('machine_events',CASE wanted_topic WHEN 'machine_updates' THEN 'app:' ELSE 'account:' END||account_id),
  CASE WHEN paperboat.topic_invalidates_peer_policy(wanted_topic) THEN pg_notify('machine_events','policy:account:'||account_id) END
 FROM bumped;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_topics(teams text[], topics text[]) RETURNS void
    LANGUAGE sql AS $$
 WITH bumped AS (
  INSERT INTO paperboat.team_topic_bumps(team_id, topic)
  SELECT t.team_id, topic FROM paperboat.teams t CROSS JOIN unnest(topics) topic WHERE t.team_id = ANY (teams)
  RETURNING team_id, topic)
 SELECT pg_notify('machine_events', CASE topic WHEN 'machine_updates' THEN 'app:team:' ELSE 'team:' END || team_id),
  CASE WHEN paperboat.topic_invalidates_peer_policy(topic) THEN pg_notify('machine_events', 'policy:team:' || team_id) END
 FROM bumped;
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
