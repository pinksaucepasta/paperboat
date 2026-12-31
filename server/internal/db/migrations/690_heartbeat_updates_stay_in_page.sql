-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- Indexes ending in a column every heartbeat moves prevent HOT updates: every heartbeat then writes every index, and
-- the constant vacuums discard cached plans. registry_expires_at filters the few ready nodes of a region.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.control_tunnel_nodes_ready_region;
CREATE INDEX CONCURRENTLY control_tunnel_nodes_ready_region ON paperboat.control_tunnel_nodes (state, ready, region);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.control_tunnel_nodes_regional_candidates;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_update_observations_env;
CREATE INDEX CONCURRENTLY user_machine_update_observations_env ON paperboat.user_machine_update_observations (environment_id);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.user_machine_update_observations_environment;
-- Room for the next version of a row on its own page.
ALTER TABLE paperboat.control_tunnel_nodes SET (fillfactor = 50);
ALTER TABLE paperboat.user_machine_update_observations SET (fillfactor = 70);

-- +goose Down
-- Forward only.
