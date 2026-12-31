-- +goose Up
-- The insert trigger of the inventory topic is per statement: it computes the union of the inserted rows' audiences
-- once and bumps each machine once (per row, a bulk insert of thousands never finishes). A new machine has no team
-- bindings yet, so its audience is its account's machines and, for a team's machine, the members'. Updates stay per row.
-- +goose StatementBegin
CREATE FUNCTION paperboat.publish_machine_inventory_inserted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM paperboat.publish_machine_topic(ARRAY(
    SELECT peer.id FROM paperboat.user_machines peer
     WHERE peer.deleted_at IS NULL AND peer.user_id IN (SELECT DISTINCT user_id FROM inserted)
    UNION
    SELECT peer.id FROM inserted i
     JOIN paperboat.team_members member ON member.team_id = i.owner_team_id AND member.active
     JOIN paperboat.user_machines peer ON peer.user_id = member.account_id AND peer.deleted_at IS NULL
     WHERE i.owner_team_id IS NOT NULL), 'inventory');
  RETURN NULL;
END $$;
-- +goose StatementEnd
DROP TRIGGER user_machines_publish_inventory_insert ON paperboat.user_machines;
CREATE TRIGGER user_machines_publish_inventory_insert
    AFTER INSERT ON paperboat.user_machines
    REFERENCING NEW TABLE AS inserted
    FOR EACH STATEMENT EXECUTE FUNCTION paperboat.publish_machine_inventory_inserted();

-- +goose Down
DROP TRIGGER user_machines_publish_inventory_insert ON paperboat.user_machines;
DROP FUNCTION paperboat.publish_machine_inventory_inserted();
CREATE TRIGGER user_machines_publish_inventory_insert
    AFTER INSERT ON paperboat.user_machines
    FOR EACH ROW EXECUTE FUNCTION paperboat.publish_machine_inventory();
