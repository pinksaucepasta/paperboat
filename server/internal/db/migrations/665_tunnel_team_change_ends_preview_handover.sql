-- +goose Up
-- A team or a member lost the tunnel (660). Once per statement: deleting a team changes thousands of rows (416).
SET LOCAL lock_timeout = '5s';
-- +goose StatementBegin
CREATE FUNCTION paperboat.end_changed_preview_handovers() RETURNS trigger LANGUAGE plpgsql SET search_path TO paperboat, pg_catalog AS $$
BEGIN
 PERFORM stop_permanent_preview(h.preview_id) FROM preview_handovers h JOIN preview_leases p ON p.id = h.preview_id
 WHERE h.tunnel_id IN (SELECT resource_id FROM changed WHERE resource_kind = 'tunnel')
  AND h.created_xid <> pg_current_xact_id()::text::bigint AND p.terminal_state = 'active';
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER team_binding_update_ends_preview_handover AFTER UPDATE ON paperboat.team_resource_bindings
    REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_changed_preview_handovers();
CREATE TRIGGER team_binding_delete_ends_preview_handover AFTER DELETE ON paperboat.team_resource_bindings
    REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_changed_preview_handovers();
CREATE TRIGGER team_grant_update_ends_preview_handover AFTER UPDATE ON paperboat.team_resource_grants
    REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_changed_preview_handovers();
CREATE TRIGGER team_grant_delete_ends_preview_handover AFTER DELETE ON paperboat.team_resource_grants
    REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_changed_preview_handovers();

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TRIGGER team_grant_delete_ends_preview_handover ON paperboat.team_resource_grants;
DROP TRIGGER team_grant_update_ends_preview_handover ON paperboat.team_resource_grants;
DROP TRIGGER team_binding_delete_ends_preview_handover ON paperboat.team_resource_bindings;
DROP TRIGGER team_binding_update_ends_preview_handover ON paperboat.team_resource_bindings;
DROP FUNCTION paperboat.end_changed_preview_handovers();
