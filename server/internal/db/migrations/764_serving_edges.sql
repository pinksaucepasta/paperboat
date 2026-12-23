-- +goose Up
-- The edge processes serving each scope ('managed' for Paperboat's, else a workspace's own), as edgeset.announceServing
-- last saw them; generation moves when they change. That is how a machine hears that an edge started or came back, instead
-- of asking for its edges every five minutes.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.serving_edges (
  scope_kind text NOT NULL CHECK (scope_kind IN ('managed', 'account', 'team')),
  scope_id text NOT NULL,
  processes text NOT NULL,
  generation bigint NOT NULL DEFAULT 1,
  PRIMARY KEY (scope_kind, scope_id)
);

-- +goose Down
-- Forward only.
