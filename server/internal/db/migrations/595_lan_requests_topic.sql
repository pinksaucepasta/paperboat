-- +goose Up
SET LOCAL lock_timeout = '5s';
-- lan_requests moves when a machine has a LAN discovery to run or a Wake-on-LAN packet to send. It names nothing a
-- peer policy document reads, so it sends no 'policy:' invalidation (453).
ALTER TABLE paperboat.machine_topic_generations DROP CONSTRAINT machine_topic_generations_topic_check;
ALTER TABLE paperboat.machine_topic_generations ADD CONSTRAINT machine_topic_generations_topic_check
 CHECK (topic IN ('machine_access','peer_network','previews','tunnels','config','inventory','machine_services','recording_policy','recipe','stored_files','team_inbox','lan_requests')) NOT VALID;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.topic_invalidates_peer_policy(topic text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
 SELECT topic NOT IN ('private_routes', 'previews', 'machine_services', 'lan_requests');
$$;
-- +goose StatementEnd

-- +goose Down
-- Forward only.
