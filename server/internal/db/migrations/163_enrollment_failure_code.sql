-- +goose Up
-- failure_code names why a dashboard enrollment was refused at approval (machine_limit_reached), so the console can say
-- it; a retry clears it.
ALTER TABLE paperboat.user_machine_pairings ADD COLUMN failure_code text
    CHECK (failure_code IS NULL OR failure_code ~ '^[a-z][a-z0-9_]{0,63}$');

-- +goose Down
ALTER TABLE paperboat.user_machine_pairings DROP COLUMN failure_code;
