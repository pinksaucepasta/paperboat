-- +goose Up
-- live_user_machines is SELECT *, which PostgreSQL expands when the view is created: migration 854's owned_since is
-- missing from it. It is the last column, so CREATE OR REPLACE VIEW adds it (as 582 did).
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE VIEW paperboat.live_user_machines AS
 SELECT * FROM paperboat.user_machines WHERE deleted_at IS NULL AND revoked_at IS NULL;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION '858 is forward-only: a view cannot drop a column with CREATE OR REPLACE'; END $$;
-- +goose StatementEnd
