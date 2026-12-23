-- +goose Up
-- See migration 800.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.account_topic_bumps DROP CONSTRAINT account_topic_bumps_topic_check;
ALTER TABLE paperboat.account_topic_bumps ADD CONSTRAINT account_topic_bumps_topic_check
  CHECK (topic IN ('machine_access', 'peer_network', 'previews', 'tunnels', 'config', 'inventory', 'machine_services', 'private_routes', 'preview_routes', 'machine_updates', 'presence')) NOT VALID;

-- +goose Down
-- Forward only.
