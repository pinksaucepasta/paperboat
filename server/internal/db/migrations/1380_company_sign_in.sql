-- +goose Up
-- A team's company sign-in with its own OIDC provider, run by this server (server/ee/teamidentity). SAML stays at WorkOS.
SET LOCAL lock_timeout = '5s';
-- Whether a member may connect the company to an account with another address than their work address.
ALTER TABLE paperboat.teams ADD COLUMN allow_private_accounts boolean NOT NULL DEFAULT false;
-- The team whose company sign-in made this browser session; no provider session of WorkOS stands behind it.
ALTER TABLE paperboat.sessions ADD COLUMN company_team_id text;
-- A company behind the hosted sign-in (SAML) opened this session: what it says about the address never changes the account's.
ALTER TABLE paperboat.sessions ADD COLUMN by_company boolean NOT NULL DEFAULT false;
-- The company that made the account: the team with its own provider, or the SAML connection. Only that company opens it, and
-- only until its person has signed in to it on the usual page, which proves the mailbox. NULL: the person's own account.
ALTER TABLE paperboat.users ADD COLUMN made_by_company text;
-- Who proved the domain: WorkOS (its sync replaces those rows) or our own DNS record.
ALTER TABLE paperboat.team_sso_domains ADD COLUMN source text NOT NULL DEFAULT 'workos';

-- The DNS record that proves a team's domain. The domain counts once team_sso_domains names the team for it.
CREATE TABLE paperboat.team_domain_proofs (
 team_id text NOT NULL,
 domain text NOT NULL CHECK (domain = lower(domain) AND length(domain) BETWEEN 3 AND 253),
 token text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (team_id, domain)
);
-- A team's provider: live is the one members sign in with, the other row holds settings that wait for a test sign-in.
CREATE TABLE paperboat.team_oidc_providers (
 team_id text NOT NULL,
 live boolean NOT NULL,
 kind text NOT NULL CHECK (kind IN ('okta','microsoft','google','other')),
 issuer text NOT NULL CHECK (char_length(issuer) BETWEEN 1 AND 512),
 client_id text NOT NULL CHECK (char_length(client_id) BETWEEN 1 AND 256),
 client_secret_cipher bytea NOT NULL,
 changed_at timestamptz NOT NULL DEFAULT now(),
 -- The setup link that saved settings which still wait for their test: they end with it.
 setup_link text,
 PRIMARY KEY (team_id, live)
);
-- Who a person at the company is here, for this team only: the provider's issuer and subject, never the address alone.
CREATE TABLE paperboat.team_company_identities (
 team_id text NOT NULL,
 issuer text NOT NULL,
 subject text NOT NULL,
 account_id text NOT NULL,
 email text NOT NULL,
 -- This provider made the account and opens it (see users.made_by_company). Any other account is only connected: its person
 -- signs in to it first.
 work boolean NOT NULL,
 connected_at timestamptz NOT NULL DEFAULT now(),
 signed_in_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (team_id, issuer, subject),
 CONSTRAINT team_company_identities_account UNIQUE (team_id, account_id)
);
CREATE INDEX team_company_identities_by_account ON paperboat.team_company_identities(account_id);

-- One table for every trip to an OIDC provider: the server's own (provider_id) or a team's (team_id).
ALTER TABLE paperboat.sign_in_provider_trips
 ALTER COLUMN provider_id DROP NOT NULL,
 ADD COLUMN team_id text,
 DROP CONSTRAINT sign_in_provider_trips_purpose_check,
 ADD CONSTRAINT sign_in_provider_trips_purpose_check CHECK (CASE WHEN team_id IS NULL
  THEN provider_id IS NOT NULL AND purpose IN ('sign_in','connect','admin_panel')
  ELSE provider_id IS NULL AND purpose IN ('company','company_test') END) NOT VALID;

-- +goose StatementBegin
-- A member's company sign-in in one team; false when they are no member. A sign-in that ends a refusal tells the team's
-- machines; every one tells the member's own endpoints, whose list of workspaces says until when it counts.
CREATE FUNCTION paperboat.record_company_signin(team text, account text) RETURNS boolean
 LANGUAGE plpgsql SET search_path TO 'paperboat', 'pg_catalog' AS $$
DECLARE refused boolean := NOT team_member_sso_ok(team, account);
BEGIN
 UPDATE team_members m SET sso_verified_at=now() FROM teams t
  WHERE t.team_id=team AND t.deleted_at IS NULL AND m.team_id=t.team_id AND m.account_id=account AND m.active;
 IF NOT FOUND THEN RETURN false; END IF;
 IF refused THEN
  PERFORM publish_team_hosts_peer_network(team);
  PERFORM publish_account_topic(ARRAY[account], 'peer_network');
 END IF;
 PERFORM publish_account_topic(ARRAY[account], 'machine_access');
 RETURN true;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
-- 821's, through record_company_signin.
CREATE OR REPLACE FUNCTION paperboat.record_team_sso_signin(organization text, account text, email text) RETURNS SETOF text
 LANGUAGE plpgsql SET search_path TO 'paperboat', 'pg_catalog' AS $$
BEGIN
 INSERT INTO team_jit_requests(team_id, account_id)
 SELECT t.team_id, account FROM teams t JOIN team_sso_domains d ON d.team_id=t.team_id
 WHERE t.workos_organization_id=organization AND t.sso_jit AND t.deleted_at IS NULL
  AND d.domain=lower(split_part(email, '@', 2))
  AND NOT EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=t.team_id AND m.account_id=account AND m.active)
 ON CONFLICT(team_id, account_id) DO UPDATE SET signed_in_at=now();
 RETURN QUERY SELECT t.team_id FROM teams t WHERE t.workos_organization_id=organization AND t.deleted_at IS NULL
  AND record_company_signin(t.team_id, account);
END $$;
-- +goose StatementEnd

-- +goose Down
-- Forward only (zero users).
SELECT 1;
