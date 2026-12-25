-- +goose Up
-- The app hears that any of the account's tunnel routes changed on the topic tunnel_routes. The functions that announced it
-- as preview_routes are rewritten in place, so that each keeps its body.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.account_topic_base DROP CONSTRAINT account_topic_generations_topic_check,
 ADD CONSTRAINT account_topic_generations_topic_check CHECK (topic IN ('machine_access', 'peer_network', 'previews', 'tunnels', 'config',
  'inventory', 'machine_services', 'private_routes', 'preview_routes', 'tunnel_routes', 'machine_updates', 'presence')) NOT VALID;
ALTER TABLE paperboat.account_topic_bumps DROP CONSTRAINT account_topic_bumps_topic_check,
 ADD CONSTRAINT account_topic_bumps_topic_check CHECK (topic IN ('machine_access', 'peer_network', 'previews', 'tunnels', 'config',
  'inventory', 'machine_services', 'private_routes', 'preview_routes', 'tunnel_routes', 'machine_updates', 'presence')) NOT VALID;

-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_tunnel_routes(account_ids text[]) RETURNS void LANGUAGE sql AS $$
 WITH bumped AS (
  INSERT INTO paperboat.account_topic_bumps(account_id, topic)
  SELECT u.id, 'tunnel_routes' FROM paperboat.users u WHERE u.id = ANY (account_ids)
  RETURNING account_id)
 SELECT pg_notify('machine_events','app:'||account_id) FROM bumped;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE definition text;
BEGIN
 FOR definition IN SELECT pg_get_functiondef(p.oid) FROM pg_proc p WHERE p.pronamespace = 'paperboat'::regnamespace
   AND p.prosrc LIKE '%paperboat.publish\_preview\_routes(%' LOOP
  EXECUTE replace(definition, 'paperboat.publish_preview_routes(', 'paperboat.publish_tunnel_routes(');
 END LOOP;
END $$;
-- +goose StatementEnd
DROP FUNCTION paperboat.publish_preview_routes(text[]);

-- +goose Down
SELECT 1;
