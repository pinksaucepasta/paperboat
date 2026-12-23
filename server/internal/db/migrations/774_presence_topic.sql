-- +goose Up
-- The topic "presence" (a machine came online or went offline) changes nobody's access. The function is that of migration
-- 595 with this one topic more.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.topic_invalidates_peer_policy(topic text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
 SELECT topic NOT IN ('private_routes', 'previews', 'machine_services', 'lan_requests', 'presence');
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
