-- +goose Up
-- role is what the terminal's owner lets one guest do; NULL is what the join code gives. signed_in marks a guest whose
-- display_name is that of the account they were signed in to; it gives no rights.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.terminal_guest_sessions ADD COLUMN role text, ADD COLUMN signed_in boolean NOT NULL DEFAULT false;
ALTER TABLE paperboat.terminal_guest_sessions ADD CONSTRAINT terminal_guest_sessions_role_check CHECK (role IN ('viewer','interactive')) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
