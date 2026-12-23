-- +goose Up
-- What pbh last said about the machine a managed node runs on (nodemetrics.HostUsage), one row per reporting node.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.managed_host_usage (
    node_id text PRIMARY KEY REFERENCES paperboat.control_tunnel_nodes(id) ON DELETE CASCADE,
    usage jsonb NOT NULL,
    reported_at timestamptz NOT NULL
);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.managed_host_usage;
