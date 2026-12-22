-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- Two indexes ended in a column that every heartbeat moves, so no heartbeat could be a HOT update: each one wrote a new
-- entry into every index of the table, and the dead entries had the 26-row control_tunnel_nodes vacuumed every minute
-- (36,109 times in 25 days). A vacuum also discards every cached plan that reads the table, in every connection.
-- registry_expires_at filters the few ready nodes of a region; a machine has one update observation.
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
