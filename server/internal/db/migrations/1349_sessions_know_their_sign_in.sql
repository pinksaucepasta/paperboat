-- +goose Up
-- How a browser session began, as in pending_sign_ins.method: password, passkey, link; a provider's id, the person's name there and
-- the session's name there (sid, empty when it gives none); or company, the team and the sid. A colon between them, each name
-- escaped. A provider that signs somebody out ends the sessions it began.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.sessions ADD COLUMN method text;
ALTER TABLE paperboat.operator_sessions ADD COLUMN method text;
-- small-table: sign-ins, and only the open ones.
CREATE INDEX sessions_method ON paperboat.sessions(method text_pattern_ops) WHERE revoked_at IS NULL;
-- The sid of the company sign-in that sso_verified_at is the time of, and of one that waits for its seat.
ALTER TABLE paperboat.team_members ADD COLUMN sso_session text;
ALTER TABLE paperboat.team_jit_requests ADD COLUMN sso_session text;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
