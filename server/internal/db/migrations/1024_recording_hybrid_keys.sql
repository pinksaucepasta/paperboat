-- +goose Up
-- As 1023, for recordings.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.recording_keys
 DROP CONSTRAINT recording_keys_public_key_check,
 ADD CONSTRAINT recording_keys_public_key_check CHECK (octet_length(public_key) = 1216) NOT VALID;
ALTER TABLE paperboat.recording_key_grants
 DROP CONSTRAINT recording_key_grants_recipient_sharing_public_check,
 ADD CONSTRAINT recording_key_grants_recipient_sharing_public_check CHECK (octet_length(recipient_sharing_public) = 1216) NOT VALID;
ALTER TABLE paperboat.session_recordings
 DROP CONSTRAINT session_recordings_command_sealed_check,
 ADD CONSTRAINT session_recordings_command_sealed_check CHECK (octet_length(command_sealed) BETWEEN 1 AND 2160) NOT VALID,
 DROP CONSTRAINT session_recordings_name_sealed_check,
 ADD CONSTRAINT session_recordings_name_sealed_check CHECK (octet_length(name_sealed) BETWEEN 1 AND 1392) NOT VALID,
 DROP CONSTRAINT session_recordings_key_sealed_check,
 ADD CONSTRAINT session_recordings_key_sealed_check CHECK (octet_length(key_sealed) = 1168) NOT VALID;
ALTER TABLE paperboat.recording_shares
 DROP CONSTRAINT recording_shares_secret_sealed_check,
 ADD CONSTRAINT recording_shares_secret_sealed_check CHECK (octet_length(secret_sealed) = 1168) NOT VALID,
 DROP CONSTRAINT recording_shares_name_sealed_check,
 ADD CONSTRAINT recording_shares_name_sealed_check CHECK (octet_length(name_sealed) BETWEEN 1 AND 1392) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
