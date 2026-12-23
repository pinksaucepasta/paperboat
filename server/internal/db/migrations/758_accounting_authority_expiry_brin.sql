-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- An edge's pull renews the admissions of all its routes and moves retain_until, so with a B-tree on it every renewal wrote a new
-- row version into both indexes (4.9 million updates, 410 of them in place; 66 MB for 171,000 rows on live, 2026-12-23). A BRIN
-- index does not stop an in-place update, and rows expire in about the order they were written.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.usage_accounting_authority_retention;
CREATE INDEX CONCURRENTLY usage_accounting_authority_retention ON paperboat.usage_accounting_authorities USING brin (retain_until) WITH (pages_per_range = 16, autosummarize = on);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.usage_accounting_authority_expiry;
-- Room on the page for the new version.
ALTER TABLE paperboat.usage_accounting_authorities SET (fillfactor = 90);

-- +goose Down
-- Forward only.
