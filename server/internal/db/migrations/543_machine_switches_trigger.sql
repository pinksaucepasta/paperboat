-- +goose Up
-- A machine created, or moved to another owner or team, takes the service switches its (new) home policy gives (542).
-- The refresh writes only configured_capabilities, so it never fires this trigger again. Own migration: CREATE TRIGGER
-- holds SHARE ROW EXCLUSIVE on user_machines until commit.
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER user_machines_refresh_switches AFTER INSERT OR UPDATE OF user_id, owner_team_id ON paperboat.user_machines
 FOR EACH ROW EXECUTE FUNCTION paperboat.refresh_machine_switches_row();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER user_machines_refresh_switches ON paperboat.user_machines;
