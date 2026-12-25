-- +goose Up
-- A recording can be shared with the members of its team, as tunnels and files can.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.recording_shares
 DROP CONSTRAINT recording_shares_audience_check,
 ADD CONSTRAINT recording_shares_audience_check CHECK (audience IN ('public', 'specific_emails', 'team')) NOT VALID;

-- +goose Down
-- Forward only (zero users).
SELECT 1;
