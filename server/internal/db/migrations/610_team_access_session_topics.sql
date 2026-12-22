-- +goose Up
-- A new session of a team member may be the only thing its machine knows them by, and the machine renews its signed network
-- on peer_network. Both topics in one statement, and without naming the machine to the document cache: the session's own
-- trigger already dropped its two documents (migration 524), and every other document naming the machine still holds.
SET lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_team_access_session_topics(machine_ids text[]) RETURNS void
    LANGUAGE sql AS $$
 WITH bumped AS (
  INSERT INTO paperboat.machine_topic_generations(machine_id,topic,generation,updated_at)
  SELECT m.id,topic,1,now() FROM paperboat.user_machines m CROSS JOIN unnest(ARRAY['machine_access','peer_network']) topic
  WHERE m.id = ANY (machine_ids) ORDER BY m.id,topic
  ON CONFLICT (machine_id,topic) DO UPDATE SET generation=paperboat.machine_topic_generations.generation+1,updated_at=now()
  RETURNING machine_id)
 SELECT pg_notify('machine_events',machine_id) FROM (SELECT DISTINCT machine_id FROM bumped) b;
$$;
-- +goose StatementEnd

-- +goose Down
SET lock_timeout = '5s';
DROP FUNCTION paperboat.publish_team_access_session_topics(text[]);
