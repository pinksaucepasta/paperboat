-- +goose Up
SET LOCAL lock_timeout = '5s';
-- One row per WorkOS AuthKit authorization (consent) a hosted MCP client holds for an account: the token's sid claim.
-- WorkOS refresh tokens never expire, so the server ends an authorization max_authorization_age after created_at
-- and refuses a row with revoked_at set; workos_revoked_at records that WorkOS confirmed the revocation (until then the
-- server asks again when the client next calls). Rows of an account older than twice that age are
-- deleted when the account next connects, so the table stays bounded per account.
CREATE TABLE paperboat.mcp_authorizations (
    consent_id text PRIMARY KEY CHECK (length(consent_id) BETWEEN 1 AND 200),
    user_id text NOT NULL REFERENCES paperboat.users (id),
    client_id text NOT NULL CHECK (length(client_id) BETWEEN 1 AND 2048),
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    workos_revoked_at timestamptz,
    CHECK (workos_revoked_at IS NULL OR revoked_at IS NOT NULL)
);
CREATE INDEX mcp_authorizations_user ON paperboat.mcp_authorizations (user_id, created_at);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.mcp_authorizations;
