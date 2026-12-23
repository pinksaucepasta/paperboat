-- +goose Up
-- One server a workspace added to one of its regions. It runs tunnels (an edge), relay, or both; each has its own node
-- (selfhost_installations.server_id). slug is the ID its owner typed.
SET LOCAL lock_timeout = '5s';
CREATE TABLE paperboat.selfhost_servers (
    server_id text PRIMARY KEY,
    scope_kind text NOT NULL CHECK (scope_kind IN ('account','team')),
    scope_id text NOT NULL,
    slug text NOT NULL CHECK (slug ~ '^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$'),
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    region text NOT NULL,
    address text NOT NULL, -- the public IP address it was added at
    runs_tunnels boolean NOT NULL DEFAULT true,
    runs_relay boolean NOT NULL DEFAULT true,
    ports jsonb NOT NULL DEFAULT '{}', -- what the last check from outside saw, by "tcp/443": open or closed
    ports_firewall text NOT NULL DEFAULT '', -- the server's own firewall that does not let them in, as pbh saw it
    ports_checked_at timestamptz,
    ports_requested_at timestamptz DEFAULT now(), -- pbh still has to do its part of a check
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (scope_kind, scope_id, slug)
);
-- The one-time token in an install line. Only its hash is kept.
CREATE TABLE paperboat.selfhost_join_tokens (
    id text PRIMARY KEY,
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    scope_kind text NOT NULL CHECK (scope_kind IN ('account','team')),
    scope_id text NOT NULL,
    region text NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    created_by text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    installation_public_key bytea, -- the machine that used it; no other may
    server_id text REFERENCES paperboat.selfhost_servers(server_id) ON DELETE CASCADE,
    used_at timestamptz,
    failure text NOT NULL DEFAULT '' -- why the last try failed, for whoever waits in the console
);
CREATE INDEX selfhost_join_tokens_scope ON paperboat.selfhost_join_tokens (scope_kind, scope_id, expires_at);
CREATE INDEX selfhost_join_tokens_server ON paperboat.selfhost_join_tokens (server_id);
CREATE INDEX selfhost_join_tokens_created_by ON paperboat.selfhost_join_tokens (created_by);

-- +goose Down
DROP TABLE paperboat.selfhost_join_tokens;
DROP TABLE paperboat.selfhost_servers;
