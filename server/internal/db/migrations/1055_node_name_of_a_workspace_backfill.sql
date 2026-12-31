-- +goose Up
SET LOCAL lock_timeout = '5s';
UPDATE paperboat.selfhost_server_accounts a SET name=v.name FROM paperboat.selfhost_servers v WHERE v.server_id=a.server_id AND a.name='';

-- +goose Down
-- Forward only (zero users).
SELECT 1;
