-- +goose Up
-- live_user_machines is SELECT *, which PostgreSQL expands when the view is created: migration 580's device type
-- columns are missing from it. They are the last columns, so CREATE OR REPLACE VIEW adds them (as 456 and 570 did).
SET lock_timeout = '5s';

CREATE OR REPLACE VIEW paperboat.live_user_machines AS
 SELECT * FROM paperboat.user_machines WHERE deleted_at IS NULL AND revoked_at IS NULL;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION '582 is forward-only: a view cannot drop a column with CREATE OR REPLACE'; END $$;
-- +goose StatementEnd
