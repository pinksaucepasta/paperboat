-- +goose Up
-- See migration 785: a member may run on a team's own servers.
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER team_members_notify_carriers AFTER UPDATE OF active ON paperboat.team_members FOR EACH ROW
 WHEN (OLD.active IS DISTINCT FROM NEW.active) EXECUTE FUNCTION paperboat.notify_all_carriers();
CREATE TRIGGER team_members_notify_carriers_delete AFTER DELETE ON paperboat.team_members FOR EACH STATEMENT EXECUTE FUNCTION paperboat.notify_all_carriers();

-- +goose Down
-- Forward only.
