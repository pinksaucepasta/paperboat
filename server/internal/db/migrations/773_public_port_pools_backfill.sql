-- +goose Up
-- Data only: the numbers of workspaces on their own edges move out of Paperboat's pool. Every number has one holder so far,
-- so none can be taken.
UPDATE paperboat.tunnel_public_ports c SET owner=CASE WHEN t.owner_team_id IS NULL THEN 'account:'||t.account_id ELSE 'team:'||t.owner_team_id END
FROM paperboat.tunnels t WHERE t.id=c.tunnel_id;
SELECT paperboat.reclaim_public_ports_v1(scope_kind,scope_id) FROM paperboat.selfhost_pool_policies
WHERE capability='tunnel' AND mode='self-hosted-only' ORDER BY scope_kind,scope_id;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
