-- +goose NO TRANSACTION
-- +goose Up
-- The admin panel's lists are newest first. Payment actions and jobs are asked for by state, so their old (state, id)
-- indexes give way to (state, time, id). An address leads to who serves it, and to who signed in from it lately. IF EXISTS
-- clears an INVALID leftover on a rerun.
SET lock_timeout = '5s';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.users_newest;
CREATE INDEX CONCURRENTLY users_newest ON paperboat.users (created_at DESC, id DESC);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.teams_newest;
CREATE INDEX CONCURRENTLY teams_newest ON paperboat.teams (created_at DESC, team_id DESC);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.billing_workspace_operations_state_newest;
CREATE INDEX CONCURRENTLY billing_workspace_operations_state_newest ON paperboat.billing_workspace_operations (state, created_at DESC, idempotency_key DESC);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.billing_workspace_operations_state_page;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.control_operations_state_newest;
CREATE INDEX CONCURRENTLY control_operations_state_newest ON paperboat.control_operations (state, created_at DESC, id DESC);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.control_operations_state_page;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.billing_workspaces_state_page;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoint_routes_hostname;
CREATE INDEX CONCURRENTLY endpoint_routes_hostname ON paperboat.endpoint_routes (hostname);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_client_ip;
CREATE INDEX CONCURRENTLY audit_events_client_ip ON paperboat.audit_events (client_ip, created_at DESC) WHERE client_ip IS NOT NULL AND actor_type = 'user';
-- The errors shown to users are newest first; one is found by its request and by the operation it was part of, and a
-- diagnostic bundle by the errors it names.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.support_report_occurrences_newest;
CREATE INDEX CONCURRENTLY support_report_occurrences_newest ON paperboat.support_report_occurrences (created_at DESC, id DESC);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.diagnostic_upload_intents_failures;
CREATE INDEX CONCURRENTLY diagnostic_upload_intents_failures ON paperboat.diagnostic_upload_intents USING gin (failure_references) WHERE state = 'uploaded';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.diagnostic_upload_intents_correlation;
CREATE INDEX CONCURRENTLY diagnostic_upload_intents_correlation ON paperboat.diagnostic_upload_intents (correlation_id) WHERE state = 'uploaded';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.support_report_occurrences_request;
CREATE INDEX CONCURRENTLY support_report_occurrences_request ON paperboat.support_report_occurrences (request_id) WHERE request_id <> '';
DROP INDEX CONCURRENTLY IF EXISTS paperboat.support_report_occurrences_correlation;
CREATE INDEX CONCURRENTLY support_report_occurrences_correlation ON paperboat.support_report_occurrences (correlation_id) WHERE correlation_id <> '';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS paperboat.support_report_occurrences_newest;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.diagnostic_upload_intents_failures;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.diagnostic_upload_intents_correlation;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.support_report_occurrences_request;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.support_report_occurrences_correlation;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.users_newest;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.teams_newest;
CREATE INDEX CONCURRENTLY IF NOT EXISTS billing_workspace_operations_state_page ON paperboat.billing_workspace_operations (state, idempotency_key);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.billing_workspace_operations_state_newest;
CREATE INDEX CONCURRENTLY IF NOT EXISTS control_operations_state_page ON paperboat.control_operations (state, id);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.control_operations_state_newest;
CREATE INDEX CONCURRENTLY IF NOT EXISTS billing_workspaces_state_page ON paperboat.billing_workspaces (state, id);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.endpoint_routes_hostname;
DROP INDEX CONCURRENTLY IF EXISTS paperboat.audit_events_client_ip;
