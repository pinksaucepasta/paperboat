-- +goose Up
SET lock_timeout = '5s';
DROP TABLE paperboat.team_config_defaults;
DROP FUNCTION paperboat.publish_team_config_default();

-- +goose Down
SET lock_timeout = '5s';
CREATE TABLE paperboat.team_config_defaults (
    team_id text PRIMARY KEY REFERENCES paperboat.teams(team_id) ON DELETE CASCADE,
    provider text NOT NULL CHECK (length(provider) >= 1 AND length(provider) <= 32),
    external_repository_id text NOT NULL CHECK (length(external_repository_id) >= 1 AND length(external_repository_id) <= 128),
    display_name text NOT NULL CHECK (length(display_name) >= 1 AND length(display_name) <= 128),
    branch text NOT NULL CHECK (length(branch) >= 1 AND length(branch) <= 255),
    version bigint DEFAULT 1 NOT NULL CHECK (version > 0),
    updated_by text NOT NULL REFERENCES paperboat.users(id),
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_team_config_default() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(
    (SELECT coalesce(array_agg(machine_id), '{}'::text[]) FROM paperboat.control_config_assignments WHERE adopted_team_id = NEW.team_id), 'config');
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER team_config_defaults_publish
    AFTER INSERT OR UPDATE OF version ON paperboat.team_config_defaults
    FOR EACH ROW EXECUTE FUNCTION paperboat.publish_team_config_default();
