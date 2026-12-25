-- +goose Up
-- Temporary tunnels moved from the topic previews to the topic tunnels, but the list of topics that name nothing a peer policy
-- document reads (migration 453) still said previews: every start, stop and health change of a temporary tunnel dropped all
-- documents of its account. The tables a document reads (tunnels and tunnel_routes too) notify 'policy:<key>' themselves.
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.topic_invalidates_peer_policy(topic text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
 SELECT topic NOT IN ('private_routes', 'tunnels', 'machine_services', 'lan_requests', 'presence', 'machine_updates');
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
SELECT 1;
