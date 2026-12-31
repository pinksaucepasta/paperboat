-- +goose NO TRANSACTION
-- +goose Up
SET lock_timeout = '5s';
-- An edge's pull renews all its admissions and moves retain_until, so a B-tree on it prevents HOT updates and bloats
-- the indexes. A BRIN index does not, and rows expire about in the order written.
DROP INDEX CONCURRENTLY IF EXISTS paperboat.usage_accounting_authority_retention;
CREATE INDEX CONCURRENTLY usage_accounting_authority_retention ON paperboat.usage_accounting_authorities USING brin (retain_until) WITH (pages_per_range = 16, autosummarize = on);
DROP INDEX CONCURRENTLY IF EXISTS paperboat.usage_accounting_authority_expiry;
-- Room on the page for the new version.
ALTER TABLE paperboat.usage_accounting_authorities SET (fillfactor = 90);

-- +goose Down
-- Forward only.
