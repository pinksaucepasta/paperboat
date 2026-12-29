-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A policy's added-by: targets are stored among its tags (teams/policy_store.go), so every check that knows tags knows
-- them. A save writes them for the machines in the team then; this keeps them right as machines join and leave.
-- +goose StatementBegin
CREATE FUNCTION paperboat.keep_added_by_targets() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 IF NEW.active THEN
  INSERT INTO workspace_policy_tags(policy_id, tag, machine_id)
  SELECT p.id, a.tag, m.id FROM workspace_policies p JOIN user_machines m ON m.id = NEW.resource_id
  CROSS JOIN LATERAL (SELECT 'added-by:user:#' || m.user_id AS tag
   UNION ALL SELECT 'added-by:' || g.group_name FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.account_id = m.user_id
    AND starts_with(g.group_name, 'group:')) a
  WHERE p.team_id = NEW.team_id
   AND (EXISTS(SELECT 1 FROM workspace_policy_rules r WHERE r.policy_id = p.id AND r.target_kind = 'tag' AND r.target_id = a.tag)
    OR position('"' || a.tag || '"' IN p.source) > 0) -- config_sync names it: those rules have no rows
  ON CONFLICT DO NOTHING;
 ELSE
  DELETE FROM workspace_policy_tags t USING workspace_policies p
  WHERE p.id = t.policy_id AND p.team_id = NEW.team_id AND t.machine_id = NEW.resource_id AND starts_with(t.tag, 'added-by:');
 END IF;
 RETURN NULL;
END $$;
-- +goose StatementEnd

-- Row triggers fire in name order: this one is before those that tell the machine's audience.
CREATE TRIGGER added_by_targets AFTER INSERT OR UPDATE OF active ON paperboat.team_resource_bindings
    FOR EACH ROW WHEN (NEW.resource_kind = 'machine') EXECUTE FUNCTION paperboat.keep_added_by_targets();

-- Once for the statement: a deleted team takes thousands of bindings with it.
-- +goose StatementBegin
CREATE FUNCTION paperboat.end_added_by_targets_of_deleted_bindings() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
 DELETE FROM paperboat.workspace_policy_tags t USING paperboat.workspace_policies p, deleted d
 WHERE d.resource_kind = 'machine' AND p.team_id = d.team_id AND t.policy_id = p.id AND t.machine_id = d.resource_id AND starts_with(t.tag, 'added-by:');
 RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER added_by_targets_of_deleted AFTER DELETE ON paperboat.team_resource_bindings
    REFERENCING OLD TABLE AS deleted FOR EACH STATEMENT EXECUTE FUNCTION paperboat.end_added_by_targets_of_deleted_bindings();

-- +goose Down
-- Forward only.
