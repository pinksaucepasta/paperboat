-- +goose Up
-- Every relay of a workspace is in its pool (migration 1233): a pool names none.
SET LOCAL lock_timeout = '5s';
UPDATE paperboat.selfhost_pool_policies SET installation_ids='{}' WHERE capability='relay' AND installation_ids<>'{}';

-- +goose Down
SELECT 1;
