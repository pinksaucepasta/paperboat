-- +goose Up
-- Own migration: CREATE TRIGGER holds SHARE ROW EXCLUSIVE on workspace_policies until commit (544 has the function).
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER workspace_policies_personal_peer_network AFTER INSERT OR UPDATE OF version ON paperboat.workspace_policies
 FOR EACH ROW WHEN (NEW.team_id IS NULL) EXECUTE FUNCTION paperboat.publish_personal_policy_peer_network();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER workspace_policies_personal_peer_network ON paperboat.workspace_policies;
