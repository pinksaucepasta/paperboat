-- +goose Up
-- Every service a machine had switched off (pb machine capabilities, now deleted) becomes a src ["*"] deny rule in its
-- home policy (the owner's personal policy, or the owning team's), so access is identical before and after (540): terminal -> terminal + exec, managed SSH ->
-- managed_ssh, file receive -> files, previews and tunnels -> preview_manage + tunnel_manage + private_access. The
-- machine's switch column is left as it is: it already equals what the new rules give, and from 542 on the server
-- keeps it derived from the policy. Data only, no DDL; the rows are
-- the few machines with a switch off, so one statement per owner is bounded.
-- A personal policy that is not plain JSON (it has comments) cannot be rewritten here: the migration stops and names
-- the account rather than change its access silently.
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
DO $$
DECLARE
  o record;
  added jsonb;
  doc jsonb;
  base integer;
  pid bigint;
  next_version bigint;
  next_source text;
BEGIN
  FOR o IN
    SELECT m.owner_team_id AS team_id, CASE WHEN m.owner_team_id IS NULL THEN m.user_id END AS owner, jsonb_agg(jsonb_build_object(
      'src', jsonb_build_array('*'),
      'dst', jsonb_build_array('machine:#' || m.id),
      'deny', to_jsonb(ARRAY(
        SELECT a FROM unnest(ARRAY['terminal','exec','managed_ssh','files','preview_manage','tunnel_manage','private_access']) a
        WHERE (a IN ('terminal','exec') AND NOT m.configured_capabilities @> ARRAY['terminal_host'])
           OR (a = 'managed_ssh' AND NOT m.configured_capabilities @> ARRAY['ssh_host'])
           OR (a = 'files' AND NOT m.configured_capabilities @> ARRAY['file_receive'])
           OR (a IN ('preview_manage','tunnel_manage','private_access') AND NOT m.configured_capabilities @> ARRAY['preview_launch']))),
      'note', 'Turned off on this machine (was pb machine capabilities)') ORDER BY m.id) AS rules
    FROM paperboat.user_machines m
    WHERE m.deleted_at IS NULL AND m.revoked_at IS NULL
      AND NOT m.configured_capabilities @> ARRAY['terminal_host','ssh_host','file_receive','preview_launch']
    GROUP BY 1, 2 ORDER BY 1, 2
  LOOP
    added := o.rules;
    pid := NULL;
    next_source := NULL;
    SELECT id, version + 1, source INTO pid, next_version, next_source FROM paperboat.workspace_policies
    WHERE (o.team_id IS NULL AND owner_account = o.owner) OR team_id = o.team_id FOR UPDATE;
    BEGIN
      doc := coalesce(next_source, '{}')::jsonb;
    EXCEPTION WHEN invalid_text_representation THEN
      RAISE EXCEPTION 'policy of % has comments; add its machine deny rules by hand (pb policy edit) and rerun', coalesce(o.team_id, o.owner);
    END;
    IF jsonb_typeof(doc -> 'rules') IS DISTINCT FROM 'array' THEN
      doc := doc || jsonb_build_object('rules', '[]'::jsonb);
    END IF;
    base := jsonb_array_length(doc -> 'rules');
    next_source := jsonb_pretty(doc || jsonb_build_object('rules', (doc -> 'rules') || added));
    IF pid IS NULL THEN
      INSERT INTO paperboat.workspace_policies(team_id, owner_account, version, source, digest, message)
      VALUES (o.team_id, o.owner, 1, next_source, 'sha256:' || encode(sha256(convert_to(next_source, 'UTF8')), 'hex'), 'Machine service switches moved into the policy')
      RETURNING id, version INTO pid, next_version;
    END IF;
    -- Rules before the version: advancing the version runs the trigger that revokes sessions the new rules no longer allow.
    INSERT INTO paperboat.workspace_policy_rules(policy_id, rule, deny, subject_kind, subject_id, target_kind, target_id, action, ports)
    SELECT pid, base + (r.ord - 1)::integer, true, 'all', '', 'machine', substr(r.rule -> 'dst' ->> 0, length('machine:#') + 1), d.action, int4range(1, 65536)
    FROM jsonb_array_elements(added) WITH ORDINALITY AS r(rule, ord)
    CROSS JOIN LATERAL jsonb_array_elements_text(r.rule -> 'deny') AS d(action);
    IF next_version > 1 THEN
      UPDATE paperboat.workspace_policies SET version = next_version, source = next_source,
        digest = 'sha256:' || encode(sha256(convert_to(next_source, 'UTF8')), 'hex'), updated_at = now(), updated_by = NULL,
        updated_with_api_token = NULL, message = 'Machine service switches moved into the policy'
      WHERE id = pid;
    END IF;
    INSERT INTO paperboat.workspace_policy_versions(policy_id, version, kind, source, digest, message)
    SELECT id, version, CASE WHEN version = 1 THEN 'migrated' ELSE 'rewritten' END, source, digest, message
    FROM paperboat.workspace_policies WHERE id = pid;
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only: the switch these rules replace no longer exists.
