-- +goose Up
SET LOCAL lock_timeout = '5s';
-- An exit node is offered in one workspace: team_id NULL is the owner's Personal. user_machines.exit_node_offered was one
-- flag for all of them, so a machine offered in Personal was an exit node of every team it was shared into.
CREATE TABLE paperboat.machine_exit_offers (
    machine_id text NOT NULL REFERENCES paperboat.user_machines(id) ON DELETE CASCADE,
    team_id text REFERENCES paperboat.teams(team_id) ON DELETE CASCADE,
    offered_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (machine_id, team_id)
);
CREATE INDEX machine_exit_offers_team ON paperboat.machine_exit_offers(team_id);

-- +goose Down
-- Forward only.
