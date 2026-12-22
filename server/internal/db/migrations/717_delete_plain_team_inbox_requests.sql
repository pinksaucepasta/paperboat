-- +paperboat post-deploy
-- +goose Up
-- The previous server's live requests hold readable file names, and no count the new one could show.
SET lock_timeout = '5s';
DELETE FROM paperboat.team_inbox_requests WHERE sealed_manifest IS NULL;

-- +goose Down
SELECT 1;
