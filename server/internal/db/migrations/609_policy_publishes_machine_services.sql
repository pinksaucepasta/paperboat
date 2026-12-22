-- +goose Up
-- A rule on one published service changes what its people reach but not their list of machines, and a computer reads its
-- services again on the machine_services topic: without that topic it could keep the old ones for 5 minutes.
SET lock_timeout = '5s';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.publish_team_members_inventory(wanted_team text) RETURNS void
    LANGUAGE sql AS $$
 SELECT paperboat.publish_account_topic(coalesce((SELECT array_agg(m.account_id) FROM paperboat.team_members m
  WHERE m.team_id = wanted_team AND m.active), '{}'::text[]), topic) FROM unnest(ARRAY['inventory', 'machine_access', 'machine_services']) topic;
$$;
-- +goose StatementEnd

-- +goose Down
SET lock_timeout = '5s';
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
