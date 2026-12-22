-- +goose Up
-- live_user_machines is SELECT *, which PostgreSQL expands when the view is created: 597's exit node offer is missing
-- from it. It is the last column, so CREATE OR REPLACE VIEW adds it (as 456, 570 and 582 did).
SET lock_timeout = '5s';

CREATE OR REPLACE VIEW paperboat.live_user_machines AS
 SELECT * FROM paperboat.user_machines WHERE deleted_at IS NULL AND revoked_at IS NULL;

-- +goose Down
-- Forward only.
