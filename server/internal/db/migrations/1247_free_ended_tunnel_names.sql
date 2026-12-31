-- +goose Up
-- The names of tunnels that were deleted or expired before 1246, which kept them.
SET LOCAL lock_timeout = '5s';
DELETE FROM paperboat.managed_hostnames m WHERE m.resource_kind = 'tunnel'
 AND NOT EXISTS (SELECT 1 FROM paperboat.tunnels t WHERE t.id = m.resource_id AND t.deleted_at IS NULL AND t.summary_code <> 'expired');

-- +goose Down
SELECT 1;
