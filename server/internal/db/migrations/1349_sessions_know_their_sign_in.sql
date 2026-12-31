-- +goose Up
-- How a browser session began, as in pending_sign_ins.method: password, passkey, link, or the provider's id and, each after a colon
-- and escaped, the session's name (empty when it gives none) and the person's at the provider. A provider that signs somebody out ends the sessions it began.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.sessions ADD COLUMN method text;
ALTER TABLE paperboat.operator_sessions ADD COLUMN method text;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
