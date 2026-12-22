-- +goose Up
-- People type keys into recipes, so a recipe's file is stored encrypted (internal/db sealed.go): sealed holds source and
-- canonical, which stay empty in new rows. config_repository is the one part SQL matches: the name of the config
-- repository the recipe uses. `migrate` seals the older rows after the deploy; the next release drops the two columns.
SET lock_timeout = '5s';
ALTER TABLE paperboat.recipes ADD COLUMN sealed bytea, ADD COLUMN config_repository text NOT NULL DEFAULT '';

-- +goose Down
SET lock_timeout = '5s';
ALTER TABLE paperboat.recipes DROP COLUMN sealed, DROP COLUMN config_repository;
