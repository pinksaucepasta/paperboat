-- +paperboat post-deploy
-- +goose Up
-- contract-after: 714
-- Recipes and tunnel rules are stored encrypted (recipes.sealed, tunnel_routes.sealed_rules); these held them before.
SET LOCAL lock_timeout = '5s';
SELECT pg_advisory_xact_lock(1885686843); -- tunnel_routes triggers lock shared 443 names
ALTER TABLE paperboat.recipes DROP COLUMN source, DROP COLUMN canonical;
ALTER TABLE paperboat.tunnel_routes DROP COLUMN rewrite_rules;

-- +goose Down
-- Forward only.
SELECT 1;
