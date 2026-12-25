-- +goose Up
-- The pb sign-in a machine last said it has. A machine that keeps files for an offline computer hands them over with it,
-- so only a machine with one is offered to keep them.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.machine_sign_ins (
    machine_id text PRIMARY KEY REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    session_id text NOT NULL REFERENCES paperboat.cli_client_sessions(id) ON DELETE CASCADE
);
CREATE INDEX machine_sign_ins_session ON paperboat.machine_sign_ins (session_id);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.machine_sign_ins;
