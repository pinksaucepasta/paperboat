-- +goose Up
SET LOCAL lock_timeout = '5s';
-- What became of a wake request: the publishing machine takes it, then reports whether the device answered, or why
-- no packet left.
ALTER TABLE paperboat.machine_lan_wakes
    ADD COLUMN taken boolean NOT NULL DEFAULT false,
    ADD COLUMN answered boolean,
    ADD COLUMN error text NOT NULL DEFAULT '';

-- +goose Down
-- Forward only.
