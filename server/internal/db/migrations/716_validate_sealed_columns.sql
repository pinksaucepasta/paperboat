-- +goose Up
SET lock_timeout = '5s';
ALTER TABLE paperboat.tunnel_routes VALIDATE CONSTRAINT tunnel_routes_sealed_rules_check;
ALTER TABLE paperboat.team_inbox_requests VALIDATE CONSTRAINT team_inbox_requests_sealed_manifest_check;
ALTER TABLE paperboat.team_inbox_requests VALIDATE CONSTRAINT team_inbox_requests_sealed_keys_check;

-- +goose Down
SELECT 1;
