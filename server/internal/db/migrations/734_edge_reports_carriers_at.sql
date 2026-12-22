-- +goose Up
-- When an edge last reported its carriers (POST /v1/edge/runtime/carrier-observations), once per node. It was kept on
-- every carrier, so each unchanged carrier was written again every minute: at 10,000 machines 500 rows of 2 KB a second.
-- A carrier's ready state is written when it changes; it counts while its edge keeps reporting.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.control_tunnel_nodes ADD COLUMN carriers_reported_at timestamptz NOT NULL DEFAULT now();

-- +goose Down
-- Forward only.
