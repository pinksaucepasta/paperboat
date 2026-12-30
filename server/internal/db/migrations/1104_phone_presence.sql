-- +goose Up
-- small-table: phones holds one row per installed app; nullable columns rewrite nothing and the index holds the online few.
-- A phone is online as a computer is (796): presence_server is the server process that holds its account wait, seen_at is
-- when that last was once the process let it go; both are cleared by the offline sweep.
SET lock_timeout = '5s';
ALTER TABLE paperboat.phones ADD COLUMN presence_server text, ADD COLUMN seen_at timestamptz;
CREATE INDEX phones_online ON paperboat.phones (id) WHERE presence_server IS NOT NULL OR seen_at IS NOT NULL;

-- +goose Down
SET lock_timeout = '5s';
DROP INDEX paperboat.phones_online;
ALTER TABLE paperboat.phones DROP COLUMN presence_server, DROP COLUMN seen_at;
