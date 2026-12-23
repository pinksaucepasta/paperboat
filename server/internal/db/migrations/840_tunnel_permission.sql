-- +goose Up
-- Temporary tunnels were a kind of their own (previews) with their own permission, preview_manage. They are tunnels now, so
-- the stored policies, API token scopes and recipe reaches name tunnels, and nobody gains access: a deny on previews becomes
-- a deny on tunnels, an allow on previews alone goes away, and default_access is the stricter of the two. A rule that names a
-- preview made permanent names its tunnel; every other preview ends with this release. Data only.
-- The deny rows for preview_manage stay for the server version this one replaces; a post-deploy migration drops them.
-- A policy file with comments loses them in the version written here; the version before it keeps them.
SET LOCAL lock_timeout = '5s';

-- +goose StatementBegin
-- A policy file (JSON with comments and trailing commas) as JSON.
CREATE FUNCTION paperboat.policy_json_840(source text) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
SELECT regexp_replace(regexp_replace(source, '("(?:\\.|[^"\\])*")|//[^\n]*|/\*(?:[^*]|\*+[^*/])*\*+/', '\1', 'g'),
 '("(?:\\.|[^"\\])*")|,(\s*[]}])', '\1\2', 'g')::jsonb
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- An allow (or a test's) list without preview_manage; a deny list with tunnel_manage for it.
CREATE FUNCTION paperboat.policy_actions_840(actions jsonb, denies boolean) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
SELECT coalesce(jsonb_agg(v ORDER BY o), '[]'::jsonb) FROM (
 SELECT CASE WHEN a = 'preview_manage' THEN 'tunnel_manage' ELSE a END AS v, min(ord) AS o
 FROM jsonb_array_elements_text(actions) WITH ORDINALITY AS x(a, ord) WHERE denies OR a <> 'preview_manage' GROUP BY 1) kept
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- One target: the tunnel for a preview made permanent (stored as #<id>, in an API token as <id>), NULL for another preview.
CREATE FUNCTION paperboat.policy_target_840(target text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT CASE WHEN target NOT LIKE 'preview:%' THEN target
 ELSE (SELECT 'tunnel:#' || h.tunnel_id FROM paperboat.preview_handovers h WHERE h.preview_id = ltrim(substr(target, 9), '#')) END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION paperboat.policy_targets_840(targets jsonb) RETURNS jsonb LANGUAGE sql STABLE AS $$
SELECT coalesce(jsonb_agg(v ORDER BY o), '[]'::jsonb) FROM (
 SELECT paperboat.policy_target_840(t) AS v, min(ord) AS o FROM jsonb_array_elements_text(targets) WITH ORDINALITY AS x(t, ord) GROUP BY 1) kept
WHERE v IS NOT NULL
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The entries of a rules list, a token scope or a recipe reach that stay, with their old place: one without a target or an
-- action left goes away.
CREATE FUNCTION paperboat.policy_entries_840(entries jsonb) RETURNS TABLE(entry jsonb, was integer, place integer) LANGUAGE sql STABLE AS $$
SELECT e, (ord - 1)::integer, (row_number() OVER (ORDER BY ord) - 1)::integer FROM (
 SELECT ord, r || jsonb_build_object('dst', paperboat.policy_targets_840(r -> 'dst'))
  || CASE WHEN r ? 'allow' THEN jsonb_build_object('allow', paperboat.policy_actions_840(r -> 'allow', false)) ELSE '{}' END
  || CASE WHEN r ? 'deny' THEN jsonb_build_object('deny', paperboat.policy_actions_840(r -> 'deny', true)) ELSE '{}' END AS e
 FROM jsonb_array_elements(entries) WITH ORDINALITY AS x(r, ord)) converted
WHERE e -> 'dst' <> '[]' AND coalesce(e -> 'allow', e -> 'deny') <> '[]'
$$;
-- +goose StatementEnd

-- The rows the policies are enforced by, also of rules that say "*". Before the files: a policy's new version ends what its
-- rows no longer allow.
INSERT INTO paperboat.workspace_policy_rules(policy_id, rule, deny, subject_kind, subject_id, target_kind, target_id, action, ports)
SELECT DISTINCT policy_id, rule, deny, subject_kind, subject_id, target_kind, target_id, 'tunnel_manage', ports FROM paperboat.workspace_policy_rules r
WHERE action = 'preview_manage' AND deny AND NOT EXISTS (SELECT 1 FROM paperboat.workspace_policy_rules t WHERE t.action = 'tunnel_manage'
 AND (t.policy_id, t.rule, t.deny, t.subject_kind, t.subject_id, t.target_kind, t.target_id) = (r.policy_id, r.rule, r.deny, r.subject_kind, r.subject_id, r.target_kind, r.target_id));
INSERT INTO paperboat.workspace_policy_rules(policy_id, rule, deny, subject_kind, subject_id, target_kind, target_id, action, ports)
SELECT r.policy_id, r.rule, r.deny, r.subject_kind, r.subject_id, 'tunnel', h.tunnel_id, r.action, r.ports
FROM paperboat.workspace_policy_rules r JOIN paperboat.preview_handovers h ON h.preview_id = r.target_id
WHERE r.target_kind = 'preview' AND NOT EXISTS (SELECT 1 FROM paperboat.workspace_policy_rules t WHERE t.target_kind = 'tunnel' AND t.target_id = h.tunnel_id
 AND (t.policy_id, t.rule, t.deny, t.subject_kind, t.subject_id, t.action) = (r.policy_id, r.rule, r.deny, r.subject_kind, r.subject_id, r.action));
DELETE FROM paperboat.workspace_policy_rules WHERE action = 'preview_manage' AND NOT deny;

-- +goose StatementBegin
DO $$
DECLARE
  o record;
  doc jsonb;
  next jsonb;
  next_source text;
BEGIN
  FOR o IN SELECT id, version, source FROM paperboat.workspace_policies WHERE source LIKE '%preview%' ORDER BY id FOR UPDATE LOOP
    doc := paperboat.policy_json_840(o.source);
    next := doc;
    IF jsonb_typeof(doc -> 'default_access') = 'object' AND doc -> 'default_access' ? 'previews' THEN
      next := next || jsonb_build_object('default_access', jsonb_build_object('tunnels', CASE
        WHEN 'private' IN (doc #>> '{default_access,previews}', coalesce(doc #>> '{default_access,tunnels}', 'public')) THEN 'private'
        WHEN 'team' IN (doc #>> '{default_access,previews}', coalesce(doc #>> '{default_access,tunnels}', 'public')) THEN 'team'
        ELSE 'public' END));
    END IF;
    IF jsonb_typeof(doc -> 'rules') = 'array' THEN
      next := next || jsonb_build_object('rules', (SELECT coalesce(jsonb_agg(entry ORDER BY place), '[]') FROM paperboat.policy_entries_840(doc -> 'rules')));
      DELETE FROM paperboat.workspace_policy_rules r WHERE r.policy_id = o.id
       AND r.rule NOT IN (SELECT was FROM paperboat.policy_entries_840(doc -> 'rules'));
      UPDATE paperboat.workspace_policy_rules r SET rule = e.place FROM paperboat.policy_entries_840(doc -> 'rules') e
       WHERE r.policy_id = o.id AND r.rule = e.was AND e.place <> e.was;
    END IF;
    -- A test is an expectation about previews: what is left of it still holds.
    IF jsonb_typeof(doc -> 'tests') = 'array' THEN
      next := next || jsonb_build_object('tests', (SELECT coalesce(jsonb_agg(t ORDER BY ord), '[]') FROM (
        SELECT ord, (x - 'allow' - 'deny') || jsonb_build_object('dst', paperboat.policy_target_840(x ->> 'dst'))
         || CASE WHEN paperboat.policy_actions_840(coalesce(x -> 'allow', '[]'), false) <> '[]' THEN jsonb_build_object('allow', paperboat.policy_actions_840(x -> 'allow', false)) ELSE '{}' END
         || CASE WHEN paperboat.policy_actions_840(coalesce(x -> 'deny', '[]'), false) <> '[]' THEN jsonb_build_object('deny', paperboat.policy_actions_840(x -> 'deny', false)) ELSE '{}' END AS t
        FROM jsonb_array_elements(doc -> 'tests') WITH ORDINALITY AS y(x, ord)) left_over
       WHERE t ->> 'dst' IS NOT NULL AND (t ? 'allow' OR t ? 'deny')));
    END IF;
    CONTINUE WHEN next = doc; -- the word is only in a note or a comment
    next_source := jsonb_pretty(next);
    UPDATE paperboat.workspace_policies SET version = version + 1, source = next_source,
      digest = 'sha256:' || encode(sha256(convert_to(next_source, 'UTF8')), 'hex'), updated_at = now(), updated_by = NULL,
      updated_with_api_token = NULL, updated_with_recipe = NULL, message = 'Previews are tunnels now'
    WHERE id = o.id;
    INSERT INTO paperboat.workspace_policy_versions(policy_id, version, kind, source, digest, message)
    SELECT id, version, 'rewritten', source, digest, message FROM paperboat.workspace_policies WHERE id = o.id;
  END LOOP;
END $$;
-- +goose StatementEnd

-- A token whose scope named previews only reaches nothing: it is revoked, never left without a scope (which would be all).
-- Its creator makes a new one.
WITH converted AS (
 SELECT t.id, coalesce(jsonb_agg(e.entry ORDER BY e.place) FILTER (WHERE e.entry IS NOT NULL), '[]') AS scope
 FROM paperboat.api_tokens t LEFT JOIN LATERAL paperboat.policy_entries_840(t.scope) e ON true
 WHERE t.scope::text LIKE '%preview%' GROUP BY t.id)
UPDATE paperboat.api_tokens t SET scope = CASE WHEN c.scope = '[]' THEN t.scope ELSE c.scope END,
 revoked_at = CASE WHEN c.scope = '[]' THEN coalesce(t.revoked_at, now()) ELSE t.revoked_at END,
 revoked_by = CASE WHEN c.scope = '[]' THEN coalesce(t.revoked_by, t.account_id) ELSE t.revoked_by END
FROM converted c WHERE c.id = t.id;
INSERT INTO paperboat.api_token_scope_rules(token_id, entry, target_kind, target_id, action, ports)
SELECT r.token_id, r.entry, 'tunnel', h.tunnel_id, r.action, r.ports FROM paperboat.api_token_scope_rules r
JOIN paperboat.preview_handovers h ON h.preview_id = r.target_id WHERE r.target_kind = 'preview';
DELETE FROM paperboat.api_token_scope_rules WHERE action = 'preview_manage' OR target_kind = 'preview';
INSERT INTO paperboat.recipe_reach_rules(recipe_id, entry, target_kind, target_id, action, ports)
SELECT r.recipe_id, r.entry, 'tunnel', h.tunnel_id, r.action, r.ports FROM paperboat.recipe_reach_rules r
JOIN paperboat.preview_handovers h ON h.preview_id = r.target_id WHERE r.target_kind = 'preview';
DELETE FROM paperboat.recipe_reach_rules WHERE action = 'preview_manage' OR target_kind = 'preview';

-- Machines where tunnels are off now, because previews were, say so and look at their policy again.
SELECT paperboat.publish_machine_topic(ids, 'config'), paperboat.refresh_machine_switches(ids) FROM (
 SELECT coalesce(array_agg(m.id), '{}') AS ids FROM paperboat.live_user_machines m WHERE m.configured_capabilities @> ARRAY['tunnel_host']
  AND paperboat.machine_policy_denies('', m.id, 'tunnel_manage')) off;

DROP FUNCTION paperboat.policy_entries_840(jsonb);
DROP FUNCTION paperboat.policy_targets_840(jsonb);
DROP FUNCTION paperboat.policy_target_840(text);
DROP FUNCTION paperboat.policy_actions_840(jsonb, boolean);
DROP FUNCTION paperboat.policy_json_840(text);

-- +goose Down
-- Forward only.
SELECT 1;
