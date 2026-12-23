-- +goose Up
-- Data only: the public_tcp and public_udp overrides become raw_tunnels. A workspace keeps at most one running override per
-- kind, so where both ran the larger one stays and the other ends.
UPDATE paperboat.billing_workspace_grants SET kind='raw_tunnels' WHERE kind IN ('public_tcp','public_udp');
UPDATE paperboat.billing_workspace_grants g SET revoked_at=now(),revoked_by='migration:775'
WHERE g.kind='raw_tunnels' AND g.revoked_at IS NULL AND (g.ends_at IS NULL OR g.ends_at>now())
 AND EXISTS (SELECT 1 FROM paperboat.billing_workspace_grants o WHERE o.workspace_id=g.workspace_id AND o.kind='raw_tunnels'
  AND o.revoked_at IS NULL AND (o.ends_at IS NULL OR o.ends_at>now()) AND (o.amount,o.id)>(g.amount,g.id));

-- +goose Down
-- Forward only (zero users).
SELECT 1;
