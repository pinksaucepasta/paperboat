-- +goose Up
-- The topic "presence" is an account topic (machineevents.PublishPresence).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.account_topic_base DROP CONSTRAINT account_topic_generations_topic_check;
ALTER TABLE paperboat.account_topic_base ADD CONSTRAINT account_topic_generations_topic_check
  CHECK (topic IN ('machine_access', 'peer_network', 'previews', 'tunnels', 'config', 'inventory', 'machine_services', 'private_routes', 'preview_routes', 'machine_updates', 'presence')) NOT VALID;

-- +goose Down
-- Forward only.
