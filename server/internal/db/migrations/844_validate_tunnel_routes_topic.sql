-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.account_topic_base VALIDATE CONSTRAINT account_topic_generations_topic_check;
ALTER TABLE paperboat.account_topic_bumps VALIDATE CONSTRAINT account_topic_bumps_topic_check;

-- +goose Down
-- Forward only.
SELECT 1;
