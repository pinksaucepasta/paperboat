-- +goose Up
SET LOCAL lock_timeout = '5s';
-- Store one default transfer destination per (user, workspace): '' is Personal, otherwise the team slug.
ALTER TABLE paperboat.user_transfer_destination_defaults
  ADD COLUMN workspace_team_id text NOT NULL DEFAULT '';
ALTER TABLE paperboat.user_transfer_destination_defaults
  DROP CONSTRAINT user_transfer_destination_defaults_pkey;
ALTER TABLE paperboat.user_transfer_destination_defaults
  ADD CONSTRAINT user_transfer_destination_defaults_pkey PRIMARY KEY (user_id, workspace_team_id);

-- +goose Down
-- Forward only.
