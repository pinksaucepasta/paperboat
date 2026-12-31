-- +paperboat post-deploy
-- +goose Up
-- Nothing asks for one team per machine any more (1280); the previous server did until it drained.
SET LOCAL lock_timeout = '5s';
DROP FUNCTION paperboat.recording_team(text);

-- +goose Down
SELECT 1;
