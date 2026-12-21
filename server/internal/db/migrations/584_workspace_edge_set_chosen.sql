-- +goose Up
-- A workspace's edge pair is either chosen by a person (console: Network, PUT /v1/edges/pair) or assigned by the system.
-- The system's first assignment has no latency to rank by, so it is blind; an assigned pair is re-ranked from what the
-- workspace's machines measure to every region's relay (edgeset.Rebalance), a chosen one never is. Adding a column with a constant default only
-- changes the catalog; the previous server ignores it.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.workspace_edge_sets ADD COLUMN chosen boolean NOT NULL DEFAULT false;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.workspace_edge_sets DROP COLUMN chosen;
