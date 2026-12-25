-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.browser_viewer_policies ADD CONSTRAINT browser_viewer_policies_pkey PRIMARY KEY (resource_kind, resource_id);

-- +goose Down
-- Forward only (zero users).
SELECT 1;
