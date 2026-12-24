-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Files for one's own offline machine wait like a teammate's (team_id is then "personal:<account>"), so the sender may
-- be the recipient and the scope is no row of teams (as in 327 for recordings). The source and destination machines
-- still differ. A deleted team's row stays, so nothing relied on the reference to clean up.
ALTER TABLE paperboat.team_inbox_requests DROP CONSTRAINT team_inbox_requests_check, DROP CONSTRAINT team_inbox_requests_team_id_fkey;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.team_inbox_requests ADD CONSTRAINT team_inbox_requests_check CHECK (sender_account <> recipient_account) NOT VALID;
ALTER TABLE paperboat.team_inbox_requests ADD CONSTRAINT team_inbox_requests_team_id_fkey FOREIGN KEY (team_id) REFERENCES paperboat.teams(team_id) NOT VALID;
