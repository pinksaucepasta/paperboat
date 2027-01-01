-- +goose Up
-- small-table: phone_deliveries holds only the sends that wait; two nullable columns rewrite nothing.
-- When the machine had every file (the phone is woken then) and when the phone last took a collection grant: what the
-- sender's row says ("Sending to" or "Waiting for") comes from them.
SET lock_timeout = '5s';
ALTER TABLE paperboat.phone_deliveries ADD COLUMN kept_at timestamptz, ADD COLUMN collected_at timestamptz;

-- +goose Down
SET lock_timeout = '5s';
ALTER TABLE paperboat.phone_deliveries DROP COLUMN kept_at, DROP COLUMN collected_at;
