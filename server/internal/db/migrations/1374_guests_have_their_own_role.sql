-- +goose NO TRANSACTION
-- +goose Up
-- role is what the terminal's owner lets one guest do; NULL is what the join code gives. signed_in marks a guest whose
-- display_name is that of the account they were signed in to; it gives no rights.
-- Each statement commits alone, so the check is validated without the lock that added it; a stopped run can start again.
SET lock_timeout = '5s';
ALTER TABLE paperboat.terminal_guest_sessions ADD COLUMN IF NOT EXISTS role text, ADD COLUMN IF NOT EXISTS signed_in boolean NOT NULL DEFAULT false;
ALTER TABLE paperboat.terminal_guest_sessions DROP CONSTRAINT IF EXISTS terminal_guest_sessions_role_check, ADD CONSTRAINT terminal_guest_sessions_role_check CHECK (role IN ('viewer','interactive')) NOT VALID;
ALTER TABLE paperboat.terminal_guest_sessions VALIDATE CONSTRAINT terminal_guest_sessions_role_check;
RESET lock_timeout;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
