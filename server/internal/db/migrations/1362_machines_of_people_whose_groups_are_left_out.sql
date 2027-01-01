-- +goose Up
SET LOCAL lock_timeout = '5s';
-- As in 1260, and a deny on the machines of a group at sign-in also takes those that people add whose groups the provider left out:
-- they stand in the group 'unlisted:' (policy.UnlistedGroup).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION paperboat.keep_added_by_targets() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'paperboat', 'pg_catalog'
    AS $$
BEGIN
 IF NEW.active THEN
  INSERT INTO workspace_policy_tags(policy_id, tag, machine_id)
  SELECT p.id, a.tag, m.id FROM workspace_policies p JOIN user_machines m ON m.id = NEW.resource_id
  CROSS JOIN LATERAL (SELECT 'added-by:user:#' || m.user_id AS tag
   UNION ALL SELECT 'added-by:' || g.group_name FROM workspace_policy_groups g WHERE g.policy_id = p.id AND g.account_id = m.user_id
    AND (starts_with(g.group_name, 'group:') OR g.group_name = 'unlisted:')) a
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

-- +goose Down
-- Forward only.
SELECT 1;
