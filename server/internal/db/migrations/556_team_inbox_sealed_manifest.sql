-- +goose Up
-- A stored (team bucket) send keeps only the sender-sealed file list: the server never holds a stored file's
-- name, size or SHA-256 (L12). Live sends keep the plaintext manifest the descriptor binds. Exactly one of the
-- two is set; a stored row also carries the count and total the server enforces and reports.
-- Nullable, no default: metadata-only ADD COLUMN; the checks are NOT VALID and 557 validates them.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests ALTER COLUMN manifest DROP NOT NULL,
 ADD COLUMN sealed_manifest bytea, ADD COLUMN file_count integer, ADD COLUMN total_bytes bigint,
 ADD CONSTRAINT team_inbox_requests_one_manifest_check CHECK ((manifest IS NULL) <> (sealed_manifest IS NULL)) NOT VALID,
 ADD CONSTRAINT team_inbox_requests_sealed_manifest_check CHECK (sealed_manifest IS NULL AND file_count IS NULL AND total_bytes IS NULL
  OR octet_length(sealed_manifest) BETWEEN 29 AND 16412 AND file_count BETWEEN 1 AND 10 AND total_bytes >= 0) NOT VALID;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests DROP CONSTRAINT team_inbox_requests_sealed_manifest_check,
 DROP CONSTRAINT team_inbox_requests_one_manifest_check,
 DROP COLUMN total_bytes, DROP COLUMN file_count, DROP COLUMN sealed_manifest;
