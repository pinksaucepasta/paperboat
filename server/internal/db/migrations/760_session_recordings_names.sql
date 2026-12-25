-- +goose Up
-- What a recording is called and its data key, both sealed to the recording key by its machine (or, for a new name, by
-- someone who may replay it): the server never opens them. A terminal's window title joins an exec's command line in
-- command_sealed. 761 validates the checks.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.session_recordings ADD COLUMN name_sealed bytea,
 ADD COLUMN key_sealed bytea,
 DROP CONSTRAINT session_recordings_exec_fields_check,
 ADD CONSTRAINT session_recordings_exec_fields_check CHECK (kind = 'exec' OR run_as IS NULL AND exit_code IS NULL) NOT VALID,
 ADD CONSTRAINT session_recordings_name_sealed_check CHECK (octet_length(name_sealed) BETWEEN 1 AND 512) NOT VALID,
 ADD CONSTRAINT session_recordings_key_sealed_check CHECK (octet_length(key_sealed) = 80) NOT VALID;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'recording names are forward-only'; END $$;
-- +goose StatementEnd
