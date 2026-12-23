-- +goose Up
-- One row can move a topic by more than one: who leaves a team keeps what the team's topics gave it (817). On its own, as
-- nearly every write ends in this table.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.account_topic_bumps ADD COLUMN amount bigint NOT NULL DEFAULT 1;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.account_topic_bumps DROP COLUMN amount;
