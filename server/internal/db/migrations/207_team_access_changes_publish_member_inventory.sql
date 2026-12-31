-- +goose Up
-- A member granted access to a shared machine must be able to use it within seconds: a policy version or private access
-- change also moves the members' account inventory topic, which their daemons wait on.
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_team_members_inventory(wanted_team text) RETURNS void
    LANGUAGE sql AS $$
 SELECT paperboat.publish_account_topic(coalesce((SELECT array_agg(m.account_id) FROM paperboat.team_members m
  WHERE m.team_id = wanted_team AND m.active), '{}'::text[]), 'inventory');
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_policy_peer_network() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.team_id IS NOT NULL THEN
    PERFORM paperboat.publish_team_hosts_peer_network(NEW.team_id);
    PERFORM paperboat.publish_team_members_inventory(NEW.team_id);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_private_access_setting() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_team_hosts_peer_network(NEW.team_id);
  PERFORM paperboat.publish_team_members_inventory(NEW.team_id);
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_policy_peer_network() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.team_id IS NOT NULL THEN
    PERFORM paperboat.publish_team_hosts_peer_network(NEW.team_id);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_private_access_setting() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_team_hosts_peer_network(NEW.team_id);
  RETURN NULL;
END $$;
-- +goose StatementEnd
DROP FUNCTION paperboat.publish_team_members_inventory(text);
