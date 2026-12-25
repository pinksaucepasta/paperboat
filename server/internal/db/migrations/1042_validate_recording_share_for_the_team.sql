-- +goose Up
-- Validates the check 1041 added NOT VALID (SHARE UPDATE EXCLUSIVE: writers keep going).
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.recording_shares VALIDATE CONSTRAINT recording_shares_audience_check;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
