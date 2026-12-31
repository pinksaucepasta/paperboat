-- +goose Up
-- How a browser session began, as in pending_sign_ins.method: password, link, or the provider's id, a colon and the session's name
-- at the provider (empty when it gives none). A provider that signs somebody out ends the sessions it began.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.sessions ADD COLUMN method text;
ALTER TABLE paperboat.operator_sessions ADD COLUMN method text;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
