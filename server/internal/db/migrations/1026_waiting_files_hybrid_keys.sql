-- +goose Up
-- As 1023, for sends to a teammate and files that wait. sealed_keys holds a list's key for two machines, 3,024 bytes
-- each before base64.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests
 DROP CONSTRAINT team_inbox_requests_sealed_keys_check,
 ADD CONSTRAINT team_inbox_requests_sealed_keys_check CHECK ((sealed_keys IS NULL) = (writer_public IS NULL)
  AND octet_length(writer_public) = 32 AND octet_length(sealed_keys::text) <= 8704) NOT VALID;
ALTER TABLE paperboat.team_inbox_manifest_grants
 DROP CONSTRAINT team_inbox_manifest_grants_sharing_public_check,
 ADD CONSTRAINT team_inbox_manifest_grants_sharing_public_check CHECK (length(sharing_public) = 1216) NOT VALID,
 DROP CONSTRAINT team_inbox_manifest_grants_sealed_check,
 ADD CONSTRAINT team_inbox_manifest_grants_sealed_check CHECK (length(sealed) BETWEEN 1 AND 3024) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
