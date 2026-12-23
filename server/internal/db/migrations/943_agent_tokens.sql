-- +goose Up
SET LOCAL lock_timeout = '5s';
-- small-table: every table is new here. The token service for AI agents (server/internal/agenttokens) of a server with its own
-- accounts. What an agent may do stays in mcp_authorizations, by consent_id.
CREATE TABLE paperboat.agent_clients (
 client_id text PRIMARY KEY,
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 128),
 redirect_uris text[] NOT NULL CHECK (cardinality(redirect_uris) BETWEEN 1 AND 10),
 created_at timestamptz NOT NULL DEFAULT now(),
 connected_at timestamptz -- first consent; a client nobody consented to is deleted after a day
);
CREATE INDEX agent_clients_unused ON paperboat.agent_clients(created_at) WHERE connected_at IS NULL;
-- One request of an agent for consent: the person decides in the console, the agent then exchanges the code once.
CREATE TABLE paperboat.agent_consents (
 id text PRIMARY KEY,
 client_id text NOT NULL REFERENCES paperboat.agent_clients(client_id) ON DELETE CASCADE,
 redirect_uri text NOT NULL,
 state text NOT NULL,
 code_challenge text NOT NULL,
 user_id text REFERENCES paperboat.users(id) ON DELETE CASCADE,
 code_hash bytea UNIQUE CHECK (octet_length(code_hash) = 32),
 used_at timestamptz,
 expires_at timestamptz NOT NULL,
 CHECK ((user_id IS NULL) = (code_hash IS NULL))
);
CREATE INDEX agent_consents_client ON paperboat.agent_consents(client_id);
CREATE INDEX agent_consents_user ON paperboat.agent_consents(user_id);
CREATE INDEX agent_consents_expires ON paperboat.agent_consents(expires_at);
CREATE TABLE paperboat.agent_tokens (
 token_hash bytea PRIMARY KEY CHECK (octet_length(token_hash) = 32),
 kind text NOT NULL CHECK (kind IN ('access','refresh')),
 consent_id text NOT NULL,
 user_id text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
 client_id text NOT NULL REFERENCES paperboat.agent_clients(client_id) ON DELETE CASCADE,
 created_at timestamptz NOT NULL DEFAULT now(),
 used_at timestamptz, -- a refresh token is good for one exchange
 expires_at timestamptz NOT NULL
);
CREATE INDEX agent_tokens_consent ON paperboat.agent_tokens(consent_id);
CREATE INDEX agent_tokens_user ON paperboat.agent_tokens(user_id, client_id);
CREATE INDEX agent_tokens_client ON paperboat.agent_tokens(client_id);
CREATE INDEX agent_tokens_expires ON paperboat.agent_tokens(expires_at);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.agent_tokens;
DROP TABLE paperboat.agent_consents;
DROP TABLE paperboat.agent_clients;
