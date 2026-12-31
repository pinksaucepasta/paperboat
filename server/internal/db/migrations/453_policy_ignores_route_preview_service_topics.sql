-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The peer policy cache honours only 'policy:' notifications: private_routes, previews and machine_services bump all
-- the time and name nothing the document reads. The topic publishers send one for every other topic, and the tables
-- read through machine_service_authorities (tunnels, tunnel_routes, the service toggle) notify it themselves.

-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_peer_policy_tunnel() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_TABLE_NAME = 'tunnels' THEN
    PERFORM paperboat.publish_peer_policy(ARRAY['account:' || NEW.account_id, NEW.created_by_host_id]);
  ELSE
    PERFORM paperboat.publish_peer_policy(ARRAY(SELECT k FROM paperboat.tunnels t, LATERAL unnest(ARRAY['account:' || t.account_id, t.created_by_host_id]) k WHERE t.id = NEW.tunnel_id));
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_peer_policy_machine_service() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_peer_policy(ARRAY[NEW.id, 'account:' || NEW.user_id]);
  RETURN NULL;
END $$;
-- +goose StatementEnd

SELECT pg_advisory_xact_lock(1885686843);
CREATE TRIGGER peer_policy_tunnel_service AFTER UPDATE ON paperboat.tunnels FOR EACH ROW
 WHEN ((OLD.desired_state, OLD.access_mode, OLD.expires_at, OLD.deleted_at, OLD.created_by_host_id) IS DISTINCT FROM (NEW.desired_state, NEW.access_mode, NEW.expires_at, NEW.deleted_at, NEW.created_by_host_id))
 EXECUTE FUNCTION paperboat.publish_peer_policy_tunnel();
CREATE TRIGGER peer_policy_tunnel_route_service AFTER UPDATE ON paperboat.tunnel_routes FOR EACH ROW
 WHEN ((OLD.desired_state, OLD.deleted_at, OLD.generation, OLD.protocol, OLD.origin_address) IS DISTINCT FROM (NEW.desired_state, NEW.deleted_at, NEW.generation, NEW.protocol, NEW.origin_address))
 EXECUTE FUNCTION paperboat.publish_peer_policy_tunnel();
CREATE TRIGGER peer_policy_machine_service AFTER UPDATE ON paperboat.user_machines FOR EACH ROW
 WHEN ((OLD.personal_auto_enabled, OLD.machine_service_policy_generation) IS DISTINCT FROM (NEW.personal_auto_enabled, NEW.machine_service_policy_generation))
 EXECUTE FUNCTION paperboat.publish_peer_policy_machine_service();

-- +goose StatementBegin
CREATE FUNCTION paperboat.topic_invalidates_peer_policy(topic text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
 SELECT topic NOT IN ('private_routes', 'previews', 'machine_services');
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_account_topic(account_ids text[], wanted_topic text) RETURNS void
    LANGUAGE sql AS $$
 WITH bumped AS (
  INSERT INTO paperboat.account_topic_bumps(account_id, topic)
  SELECT u.id, wanted_topic FROM paperboat.users u WHERE u.id = ANY (account_ids)
  RETURNING account_id)
 SELECT pg_notify('machine_events','account:'||account_id),
  CASE WHEN paperboat.topic_invalidates_peer_policy(wanted_topic) THEN pg_notify('machine_events','policy:account:'||account_id) END
 FROM bumped;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_machine_topic(machine_ids text[], wanted_topic text) RETURNS void
    LANGUAGE sql AS $$
 WITH bumped AS (
  INSERT INTO paperboat.machine_topic_generations(machine_id,topic,generation,updated_at)
  SELECT m.id,wanted_topic,1,now() FROM paperboat.user_machines m
  WHERE m.id = ANY (machine_ids)
  ON CONFLICT (machine_id,topic) DO UPDATE SET generation=paperboat.machine_topic_generations.generation+1,updated_at=now()
  RETURNING machine_id)
 SELECT pg_notify('machine_events',machine_id),
  CASE WHEN paperboat.topic_invalidates_peer_policy(wanted_topic) THEN pg_notify('machine_events','policy:'||machine_id) END
 FROM bumped;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION '453 is forward-only: restore publish_account_topic from migration 450 and publish_machine_topic from migration 110'; END $$;
-- +goose StatementEnd
