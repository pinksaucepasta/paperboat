-- +goose Up
-- Which tunnel a machine made from which entry of its recipe's "tunnels" (a digest of the entry: the recipe itself is
-- stored encrypted), so an edited list of people reaches the tunnel at once.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.recipe_tunnels (
    tunnel_id text PRIMARY KEY REFERENCES paperboat.tunnels(id) ON DELETE CASCADE,
    recipe_id text NOT NULL REFERENCES paperboat.recipes(id) ON DELETE CASCADE,
    entry text NOT NULL CHECK (entry ~ '^[0-9a-f]{64}$')
);
-- Who last chose the people of the recipe's tunnels: a new tunnel gets them on this account's right.
ALTER TABLE paperboat.recipes ADD COLUMN people_by text;
CREATE INDEX recipe_tunnels_recipe ON paperboat.recipe_tunnels (recipe_id);

-- +goose Down
-- Forward only.
SELECT 1;
