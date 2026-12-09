-- +goose Up
-- Validates the checks 556 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests VALIDATE CONSTRAINT team_inbox_requests_one_manifest_check;
ALTER TABLE paperboat.team_inbox_requests VALIDATE CONSTRAINT team_inbox_requests_sealed_manifest_check;

-- +goose Down
-- Forward only.
