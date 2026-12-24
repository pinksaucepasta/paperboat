-- +goose Up
-- small-table: the table is created in this migration.
-- The GitHub repositories a team gave its machines. The server reads each with a token of the GitHub App's
-- installation, so nobody's own GitHub connection is used and it stays when the person who connected it leaves.
-- ended_at: GitHub refused the installation or the repository; an owner or admin connects it again.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.team_config_repositories (
  team_id text NOT NULL REFERENCES paperboat.teams(team_id) ON DELETE CASCADE,
  external_repository_id text NOT NULL CHECK (external_repository_id ~ '^[1-9][0-9]{0,18}$'),
  installation_id bigint NOT NULL CHECK (installation_id > 0),
  display_name text NOT NULL CHECK (length(display_name) BETWEEN 1 AND 256),
  clone_url text NOT NULL CHECK (length(clone_url) BETWEEN 1 AND 512),
  default_branch text NOT NULL CHECK (length(default_branch) BETWEEN 1 AND 255),
  connected_by text REFERENCES paperboat.users(id) ON DELETE SET NULL,
  connected_at timestamptz NOT NULL DEFAULT now(),
  ended_at timestamptz,
  PRIMARY KEY (team_id, external_repository_id)
);
CREATE INDEX team_config_repositories_connected_by ON paperboat.team_config_repositories (connected_by);

-- +goose Down
DROP TABLE paperboat.team_config_repositories;
