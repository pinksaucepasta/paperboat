-- +goose Up
-- Who watches through a browser attachment when that is no account: the network log names them, not the owner. Taken
-- at admission, because removing a guest deletes their tickets.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.native_usage_authorities ADD COLUMN guest_label text;

-- +goose Down
-- Forward only.
