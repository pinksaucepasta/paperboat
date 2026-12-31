-- +goose Up
-- Inventory refreshes are spaced by seconds, too slow for a machine just shared: access changes also move the members'
-- machine_access account topic, on which the daemon refreshes its machine list within a second.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_members_inventory(wanted_team text) RETURNS void
    LANGUAGE plpgsql AS $$
DECLARE members text[];
BEGIN
  members := coalesce((SELECT array_agg(m.account_id) FROM paperboat.team_members m
   WHERE m.team_id = wanted_team AND m.active), '{}'::text[]);
  PERFORM paperboat.publish_account_topic(members, 'inventory');
  PERFORM paperboat.publish_account_topic(members, 'machine_access');
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_members_inventory(wanted_team text) RETURNS void
    LANGUAGE sql AS $$
 SELECT paperboat.publish_account_topic(coalesce((SELECT array_agg(m.account_id) FROM paperboat.team_members m
  WHERE m.team_id = wanted_team AND m.active), '{}'::text[]), 'inventory');
$$;
-- +goose StatementEnd
