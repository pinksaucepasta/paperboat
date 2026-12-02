-- +goose Up
-- A pairing records whether its requested alias was typed by the user (--name, a named recipe) or derived from the
-- hostname. A derived name that is taken gets the next free suffix (homelab-1, homelab-2, ...): machines cloned from
-- one image share a hostname. A typed name that is taken is refused with machine_name_conflict.
-- Constant default: metadata-only column add, no table rewrite.
SET LOCAL lock_timeout = '5s';
ALTER TABLE paperboat.user_machine_pairings ADD COLUMN alias_explicit boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE paperboat.user_machine_pairings DROP COLUMN alias_explicit;
