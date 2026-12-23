-- +goose Up
-- Data only: the numbers of workspaces on their own edges move out of Paperboat's pool. Every number has one holder so far,
-- so none can be taken.
SELECT paperboat.reclaim_public_ports_v1(scope_kind,scope_id,true) FROM paperboat.selfhost_pool_policies
WHERE capability='tunnel' AND mode='self-hosted-only' ORDER BY scope_kind,scope_id;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
