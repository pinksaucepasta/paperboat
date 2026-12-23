-- +goose Up
-- What 841 converts the stored policies with; 842 drops it. Favorites never had a preview to point at.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_favorites DROP CONSTRAINT user_favorites_kind_check,
 ADD CONSTRAINT user_favorites_kind_check CHECK (kind IN ('machine', 'session')) NOT VALID;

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
-- One target: the tunnel for a preview made permanent, NULL for another preview. A policy file names both by #<id>, an API
-- token's scope a preview by its id and a tunnel by its name.
CREATE FUNCTION paperboat.policy_target_840(target text) RETURNS text LANGUAGE sql STABLE AS $$
SELECT CASE WHEN target NOT LIKE 'preview:%' THEN target
 ELSE (SELECT 'tunnel:' || CASE WHEN target LIKE 'preview:#%' THEN '#' || t.id ELSE t.name END
  FROM paperboat.preview_handovers h JOIN paperboat.tunnels t ON t.id = h.tunnel_id WHERE h.preview_id = ltrim(substr(target, 9), '#')) END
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

-- +goose Down
-- Forward only.
SELECT 1;
