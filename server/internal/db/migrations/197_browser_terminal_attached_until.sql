-- +goose Up
-- A browser terminal counts toward the plan's open terminals only while attached. attached_until is renewed while the
-- edge's control connection lives and set to now when it closes; a server that dies lets it lapse. expires_at stays
-- the authority's own bound for usage receipts.
ALTER TABLE paperboat.native_usage_authorities ADD COLUMN attached_until timestamptz;

-- +goose Down
ALTER TABLE paperboat.native_usage_authorities DROP COLUMN attached_until;
