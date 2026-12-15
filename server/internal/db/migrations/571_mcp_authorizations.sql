-- +goose Up
SET LOCAL lock_timeout = '5s';
-- One row per WorkOS AuthKit authorization (consent) a hosted MCP client holds for an account: the token's sid claim.
-- WorkOS refresh tokens never expire, so the server ends an authorization max_authorization_age after created_at
-- and refuses a row with revoked_at set; workos_revoked_at records that WorkOS confirmed the revocation (until then the
-- server asks again when the client next calls). subject is the token's WorkOS user, which the revocation names.
-- write_toolsets are the catalog toolsets whose write tools the person allowed from the console (empty: read only).
-- Rows of an account older than twice that age are deleted when the account next connects, so the table stays
-- bounded per account.
CREATE TABLE paperboat.mcp_authorizations (
    consent_id text PRIMARY KEY CHECK (length(consent_id) BETWEEN 1 AND 200),
    user_id text NOT NULL REFERENCES paperboat.users (id),
    subject text NOT NULL CHECK (length(subject) BETWEEN 1 AND 200),
    client_id text NOT NULL CHECK (length(client_id) BETWEEN 1 AND 2048),
    client_name text CHECK (length(client_name) BETWEEN 1 AND 128),
    write_toolsets text[] NOT NULL DEFAULT '{}' CHECK (cardinality(write_toolsets) <= 32),
    write_updated_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    workos_revoked_at timestamptz,
    CHECK (workos_revoked_at IS NULL OR revoked_at IS NOT NULL)
);
CREATE INDEX mcp_authorizations_user ON paperboat.mcp_authorizations (user_id, created_at);

-- One risky hosted tool call (catalog destructive or open-world) waiting for, or carrying, the person's approval:
-- bound to one authorization, one tool and the exact arguments (arguments_hash, sha256 of their canonical JSON),
-- usable once before expires_at. 'expired' is never stored: it is a pending or approved row past expires_at.
CREATE TABLE paperboat.mcp_approvals (
    id text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 200),
    consent_id text NOT NULL REFERENCES paperboat.mcp_authorizations (consent_id) ON DELETE CASCADE,
    user_id text NOT NULL REFERENCES paperboat.users (id),
    tool text NOT NULL CHECK (length(tool) BETWEEN 1 AND 64),
    arguments jsonb NOT NULL CHECK (octet_length(arguments::text) <= 65536),
    arguments_hash text NOT NULL CHECK (length(arguments_hash) = 64),
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'approved', 'denied', 'used')),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    decided_at timestamptz,
    used_at timestamptz
);
CREATE INDEX mcp_approvals_user ON paperboat.mcp_approvals (user_id, created_at);
CREATE INDEX mcp_approvals_call ON paperboat.mcp_approvals (consent_id, tool, arguments_hash);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.mcp_approvals;
DROP TABLE paperboat.mcp_authorizations;
