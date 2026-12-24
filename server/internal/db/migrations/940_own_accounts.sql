-- +goose Up
SET LOCAL lock_timeout = '5s';
-- small-table: every table is new here. Sign-in of a server with its own accounts (server/internal/signin); empty on a server
-- whose edition brings a sign-in provider.

-- A person's password and the count of wrong tries, for the password and the codes together. Every account has the row, also
-- one that only signs in through a provider (no password_hash).
CREATE TABLE paperboat.user_credentials (
 user_id text PRIMARY KEY REFERENCES paperboat.users(id) ON DELETE CASCADE,
 password_hash text,
 failed_attempts integer NOT NULL DEFAULT 0,
 locked_until timestamptz,
 -- A new person joins the chosen team once their address is confirmed; until then this remembers that they are to.
 joins_team boolean NOT NULL DEFAULT false
);
CREATE TABLE paperboat.user_totp (
 user_id text PRIMARY KEY REFERENCES paperboat.users(id) ON DELETE CASCADE,
 secret_cipher bytea NOT NULL,
 confirmed_at timestamptz,
 last_used_step bigint NOT NULL DEFAULT 0,
 next_secret_cipher bytea, -- the authenticator that replaces this one, once its first code proves it
 next_expires_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE paperboat.user_recovery_codes (
 user_id text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
 code_hash bytea NOT NULL CHECK (octet_length(code_hash) = 32),
 used_at timestamptz,
 PRIMARY KEY (user_id, code_hash)
);

-- OIDC providers an admin added. An account is known by user_identities (provider = 'oidc:' || id, the provider's own subject).
CREATE TABLE paperboat.sign_in_providers (
 id text PRIMARY KEY CHECK (id ~ '^[a-z0-9]{8,64}$'),
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
 issuer text NOT NULL CHECK (char_length(issuer) BETWEEN 1 AND 512),
 client_id text NOT NULL CHECK (char_length(client_id) BETWEEN 1 AND 256),
 client_secret_cipher bytea,
 enabled boolean NOT NULL,
 registrations boolean NOT NULL, -- it may make new accounts
 trusts_email boolean NOT NULL,  -- its addresses count as confirmed
 created_at timestamptz NOT NULL DEFAULT now()
);
-- A sign-in on its way to a provider and back: used once, by the browser that started it (browser_hash is of its cookie).
CREATE TABLE paperboat.sign_in_provider_trips (
 state_hash bytea PRIMARY KEY CHECK (octet_length(state_hash) = 32),
 browser_hash bytea NOT NULL CHECK (octet_length(browser_hash) = 32),
 provider_id text NOT NULL REFERENCES paperboat.sign_in_providers(id) ON DELETE CASCADE,
 purpose text NOT NULL CHECK (purpose IN ('sign_in','connect','admin_panel')),
 user_id text REFERENCES paperboat.users(id) ON DELETE CASCADE, -- who connects the provider
 nonce text NOT NULL,
 code_verifier text NOT NULL,
 expires_at timestamptz NOT NULL
);
CREATE INDEX sign_in_provider_trips_provider ON paperboat.sign_in_provider_trips(provider_id);
CREATE INDEX sign_in_provider_trips_user ON paperboat.sign_in_provider_trips(user_id);
CREATE INDEX sign_in_provider_trips_expires ON paperboat.sign_in_provider_trips(expires_at);

-- A sign-in that is not finished: the cookie names this row, never one of sessions, so nothing else accepts it.
CREATE TABLE paperboat.pending_sign_ins (
 token_hash bytea PRIMARY KEY CHECK (octet_length(token_hash) = 32),
 csrf_hash bytea NOT NULL CHECK (octet_length(csrf_hash) = 32),
 user_id text NOT NULL REFERENCES paperboat.users(id) ON DELETE CASCADE,
 step text NOT NULL CHECK (step IN ('password','second_factor','second_factor_setup')),
 method text NOT NULL, -- password, link, or the provider's id
 -- A provider that is connected when the sign-in is complete.
 provider_id text REFERENCES paperboat.sign_in_providers(id) ON DELETE CASCADE,
 provider_subject text,
 provider_email text,
 expires_at timestamptz NOT NULL,
 CHECK ((provider_id IS NULL) = (provider_subject IS NULL))
);
CREATE INDEX pending_sign_ins_user ON paperboat.pending_sign_ins(user_id);
CREATE INDEX pending_sign_ins_provider ON paperboat.pending_sign_ins(provider_id);
CREATE INDEX pending_sign_ins_expires ON paperboat.pending_sign_ins(expires_at);

-- One-time links. Only the hash of the secret in the address is kept; using a link deletes its row.
CREATE TABLE paperboat.sign_in_links (
 token_hash bytea PRIMARY KEY CHECK (octet_length(token_hash) = 32),
 kind text NOT NULL CHECK (kind IN ('first_admin','admin','reset','invitation','confirm_email')),
 email text NOT NULL,
 user_id text REFERENCES paperboat.users(id) ON DELETE CASCADE, -- reset, admin
 invitation_id text REFERENCES paperboat.team_invitations(invitation_id) ON DELETE CASCADE,
 mailed boolean NOT NULL, -- it went to the address, so whoever has it has the address
 created_by text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL,
 failed_attempts integer NOT NULL DEFAULT 0,
 -- confirm_email: the account that using it makes, and the browser that asked for it.
 name text NOT NULL DEFAULT '',
 password_hash text,
 browser_hash bytea,
 -- admin: also removes the second factor.
 resets_factor boolean NOT NULL DEFAULT false
);
CREATE INDEX sign_in_links_email ON paperboat.sign_in_links(email, kind);
CREATE INDEX sign_in_links_user ON paperboat.sign_in_links(user_id);
CREATE INDEX sign_in_links_invitation ON paperboat.sign_in_links(invitation_id);
CREATE INDEX sign_in_links_expires ON paperboat.sign_in_links(expires_at);

-- +goose Down
SET LOCAL lock_timeout = '5s';
DROP TABLE paperboat.sign_in_links;
DROP TABLE paperboat.pending_sign_ins;
DROP TABLE paperboat.sign_in_provider_trips;
DROP TABLE paperboat.sign_in_providers;
DROP TABLE paperboat.user_recovery_codes;
DROP TABLE paperboat.user_totp;
DROP TABLE paperboat.user_credentials;
