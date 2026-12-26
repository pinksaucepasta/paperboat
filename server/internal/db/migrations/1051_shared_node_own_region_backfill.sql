-- +goose Up
UPDATE paperboat.selfhost_server_accounts a SET region=v.region,slug=v.slug FROM paperboat.selfhost_servers v WHERE v.server_id=a.server_id AND a.region='';

-- +goose Down
-- Forward only (zero users).
SELECT 1;
