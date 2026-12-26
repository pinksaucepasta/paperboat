-- +goose Up
-- The numbers in use on own nodes are claimed per node from now on (tunnel_port_pools_v1).
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843);
SELECT paperboat.reclaim_public_ports_v1(scope_kind,scope_id) FROM paperboat.selfhost_pool_policies WHERE capability='tunnel' AND mode='self-hosted-only' ORDER BY scope_kind,scope_id;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
