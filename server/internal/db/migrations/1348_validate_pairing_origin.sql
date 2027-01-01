-- +goose Up
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_pairings VALIDATE CONSTRAINT user_machine_pairings_origin_check;
ALTER TABLE paperboat.user_machine_pairings VALIDATE CONSTRAINT user_machine_pairings_api_token_id_fkey;
ALTER TABLE paperboat.user_machine_pairings VALIDATE CONSTRAINT user_machine_pairings_recipe_id_fkey;

-- +goose Down
SELECT 1;
