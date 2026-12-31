-- +goose Up
-- What the terminal's owner lets one guest do; NULL is what the join code gives.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.terminal_guest_sessions ADD COLUMN role text;
ALTER TABLE paperboat.terminal_guest_sessions ADD CONSTRAINT terminal_guest_sessions_role_check CHECK (role IN ('viewer','interactive')) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
