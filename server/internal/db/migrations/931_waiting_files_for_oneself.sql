-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Files for one's own offline machine wait like a teammate's (team_id is then "personal:<account>"), so the sender may
-- be the recipient. The source and destination machines still differ.
ALTER TABLE paperboat.team_inbox_requests DROP CONSTRAINT team_inbox_requests_check;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests ADD CONSTRAINT team_inbox_requests_check CHECK (sender_account <> recipient_account) NOT VALID;
