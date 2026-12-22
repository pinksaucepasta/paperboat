-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
ALTER TABLE paperboat.account_topic_base VALIDATE CONSTRAINT account_topic_generations_topic_check;
ALTER TABLE paperboat.account_topic_bumps VALIDATE CONSTRAINT account_topic_bumps_topic_check;
-- The few endpoints of a machine that another machine may open (733), among the thousands of public previews it has had.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoints_openable_by_agent;
CREATE INDEX CONCURRENTLY endpoints_openable_by_agent ON paperboat.endpoints (agent_machine_id) WHERE kind = 'tunnel' OR access_mode <> 'public';

-- +goose Down
-- Forward only.
