-- +goose Up
SET LOCAL lock_timeout = '5s';
-- A tunnel could have a list for each route, and none of them says who may open the others. So no list is kept: each
-- resource keeps one row that lets in its owner only, at a generation above all it had, which ends every sign-in and
-- edge decision made under them. Preview rows, which nothing reads any more, take the same path: the new key covers them.
DELETE FROM paperboat.browser_viewer_policies AS p USING paperboat.browser_viewer_policies AS newer
WHERE newer.resource_kind = p.resource_kind AND newer.resource_id = p.resource_id
  AND (newer.generation, newer.ctid) > (p.generation, p.ctid);
UPDATE paperboat.browser_viewer_policies
SET audience = 'owner', team_id = NULL, allowed_emails = '{}', email_domain = NULL, generation = generation + 1, updated_at = now();

-- +goose Down
-- Forward only (zero users).
SELECT 1;
