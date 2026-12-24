-- +paperboat post-deploy
-- +goose Up
-- Who may open a tunnel is one list, not one for each route: the list saved last stays (1011 gives the table its new key).
-- Post-deploy: the previous server reads and saves a list for each route.
DELETE FROM paperboat.browser_viewer_policies AS p USING paperboat.browser_viewer_policies AS newer
WHERE newer.resource_kind = p.resource_kind AND newer.resource_id = p.resource_id
  AND (newer.updated_at, newer.route_id) > (p.updated_at, p.route_id);

-- +goose Down
-- Forward only (zero users).
SELECT 1;
