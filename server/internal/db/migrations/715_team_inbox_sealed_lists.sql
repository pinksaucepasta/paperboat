-- +goose Up
-- Live sends to a teammate carry their file list sealed, as stored ones do: the server holds no file name, size or hash.
-- sealed_keys is the list's key sealed to the receiving and the sending machine, by machine id, and writer_public the key
-- that signed those seals. A sealed list also names its key now, so it is 32 bytes longer.
SET lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests ADD COLUMN sealed_keys jsonb, ADD COLUMN writer_public bytea,
    DROP CONSTRAINT team_inbox_requests_sealed_manifest_check,
    ADD CONSTRAINT team_inbox_requests_sealed_manifest_check CHECK (sealed_manifest IS NULL AND file_count IS NULL AND total_bytes IS NULL
        OR octet_length(sealed_manifest) BETWEEN 61 AND 16444 AND file_count BETWEEN 1 AND 10 AND total_bytes >= 0) NOT VALID,
    ADD CONSTRAINT team_inbox_requests_sealed_keys_check CHECK ((sealed_keys IS NULL) = (writer_public IS NULL)
        AND octet_length(writer_public) = 32 AND octet_length(sealed_keys::text) <= 4096) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
