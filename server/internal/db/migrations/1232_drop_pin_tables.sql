-- +paperboat post-deploy
-- +goose Up
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.selfhost_placement_handoffs;
DROP TABLE paperboat.selfhost_placements;

-- +goose Down
SELECT 1;
