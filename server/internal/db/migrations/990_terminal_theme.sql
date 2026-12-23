-- +goose Up
SET LOCAL lock_timeout = '5s';
-- The account's default terminal theme: a theme's id (console/lib/terminal/themes.ts), or automatic. The counter moves
-- with every change of a preference, so an open console or app reads them again (machineevents.TopicPreferences).
ALTER TABLE paperboat.users
    ADD COLUMN terminal_theme text NOT NULL DEFAULT 'automatic',
    ADD COLUMN preferences_generation bigint NOT NULL DEFAULT 0;

-- +goose Down
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.users DROP COLUMN terminal_theme, DROP COLUMN preferences_generation;
