-- +paperboat post-deploy
-- +goose Up
SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS paperboat.selfhost_placement_handoffs;
DROP TABLE IF EXISTS paperboat.selfhost_placements;

-- +goose Down
SELECT 1;
