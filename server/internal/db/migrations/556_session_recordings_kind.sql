-- +goose Up
-- What a recording captured: an interactive terminal session or one pb exec run (session_id then holds the exec
-- operation id). An exec recording also keeps its command line sealed to the team recording key (only key holders
-- open it), the OS user it ran as and its exit code. A constant default adds kind without a rewrite; existing rows are
-- terminals. 557 validates the checks.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.session_recordings ADD COLUMN kind text NOT NULL DEFAULT 'terminal',
 ADD COLUMN command_sealed bytea,
 ADD COLUMN run_as text,
 ADD COLUMN exit_code integer,
 ADD CONSTRAINT session_recordings_kind_check CHECK (kind IN ('terminal', 'exec')) NOT VALID,
 ADD CONSTRAINT session_recordings_command_sealed_check CHECK (octet_length(command_sealed) BETWEEN 1 AND 2048) NOT VALID,
 ADD CONSTRAINT session_recordings_run_as_check CHECK (octet_length(run_as) <= 128) NOT VALID,
 ADD CONSTRAINT session_recordings_exec_fields_check
  CHECK (kind = 'exec' OR command_sealed IS NULL AND run_as IS NULL AND exit_code IS NULL) NOT VALID;

-- +goose Down
ALTER TABLE paperboat.session_recordings DROP COLUMN kind, DROP COLUMN command_sealed, DROP COLUMN run_as, DROP COLUMN exit_code;
