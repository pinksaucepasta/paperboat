-- +goose Up
-- machine_updates: moves when the update state of a listed machine changes. Only an open console's wait hears it ('app:'
-- key): on the inventory topic each step of a fleet update made every machine of the account list its machines again.
-- Added NOT VALID, validated in 742.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.account_topic_base DROP CONSTRAINT account_topic_generations_topic_check;
ALTER TABLE paperboat.account_topic_base ADD CONSTRAINT account_topic_generations_topic_check
  CHECK (topic IN ('machine_access', 'peer_network', 'previews', 'tunnels', 'config', 'inventory', 'machine_services', 'private_routes', 'preview_routes', 'machine_updates')) NOT VALID;

-- +goose Down
-- Forward only.
