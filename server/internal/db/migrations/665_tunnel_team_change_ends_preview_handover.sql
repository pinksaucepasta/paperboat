-- +goose Up
-- A team or a member lost the tunnel (660).
SET LOCAL lock_timeout = '5s';
CREATE TRIGGER team_binding_ends_preview_handover AFTER UPDATE OR DELETE ON paperboat.team_resource_bindings
    FOR EACH ROW EXECUTE FUNCTION paperboat.end_preview_handover();
CREATE TRIGGER team_grant_ends_preview_handover AFTER UPDATE OR DELETE ON paperboat.team_resource_grants
    FOR EACH ROW EXECUTE FUNCTION paperboat.end_preview_handover();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER team_grant_ends_preview_handover ON paperboat.team_resource_grants;
DROP TRIGGER team_binding_ends_preview_handover ON paperboat.team_resource_bindings;
