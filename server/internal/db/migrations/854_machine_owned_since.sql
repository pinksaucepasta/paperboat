-- +goose Up
-- When a machine came back from a team to its person. A member's Logs show what happened on a machine since it is
-- theirs, not what happened there while it was the team's. NULL: it has been theirs since it was enrolled.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machines ADD COLUMN owned_since timestamptz;

-- +goose Down
ALTER TABLE paperboat.user_machines DROP COLUMN owned_since;
