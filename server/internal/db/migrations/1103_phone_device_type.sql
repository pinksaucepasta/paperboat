-- +goose Up
-- small-table: phones has one row for each installed app; a nullable column rewrites nothing.
-- What the person picked as a phone's icon, as user_machines.device_type_override (NULL = Automatic, which is a phone).
SET lock_timeout = '5s';
ALTER TABLE paperboat.phones ADD COLUMN device_type_override text;

-- +goose Down
SET lock_timeout = '5s';
ALTER TABLE paperboat.phones DROP COLUMN device_type_override;
