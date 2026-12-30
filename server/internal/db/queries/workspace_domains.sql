-- name: CreateWorkspaceDomain :one
INSERT INTO workspace_domains (id, account_id, owner_team_id, hostname, challenge_reference, purpose, created_by_actor_id, created_at, updated_at, dns_next_check_at)
VALUES (sqlc.arg(id), sqlc.narg(account_id), sqlc.narg(owner_team_id), sqlc.arg(hostname), sqlc.arg(challenge_reference), sqlc.arg(purpose),
        sqlc.arg(created_by_actor_id), sqlc.arg(now), sqlc.arg(now), sqlc.arg(now))
ON CONFLICT (hostname) DO NOTHING
RETURNING *;

-- name: ListWorkspaceDomainsByHostname :many
SELECT * FROM workspace_domains WHERE hostname = sqlc.arg(hostname);

-- What a domain of the installation would take from workspaces: the name itself, every name under it, and a private domain above it.
-- name: ListWorkspaceDomainsAround :many
SELECT * FROM workspace_domains
WHERE account_id IS NOT NULL AND (hostname = sqlc.arg(hostname)::text
  OR right(hostname, length(sqlc.arg(hostname)::text) + 1) = '.' || sqlc.arg(hostname)::text
  OR purpose = 'private' AND right(sqlc.arg(hostname)::text, length(hostname) + 1) = '.' || hostname);

-- name: SetDefaultPrivateDomain :exec
UPDATE workspace_domains SET is_default = sqlc.arg(is_default), updated_at = sqlc.arg(now) WHERE id = sqlc.arg(id) AND account_id IS NULL;

-- A domain is a personal workspace's (team NULL, owned by the account), a team's, or without either the installation's.
-- name: GetWorkspaceDomain :one
SELECT * FROM workspace_domains
WHERE id = sqlc.arg(id)
  AND ((sqlc.narg(team_id)::text IS NULL AND owner_team_id IS NULL AND account_id = sqlc.narg(account_id)::text)
    OR (sqlc.narg(team_id)::text IS NOT NULL AND owner_team_id = sqlc.narg(team_id)::text)
    OR (sqlc.narg(team_id)::text IS NULL AND sqlc.narg(account_id)::text IS NULL AND account_id IS NULL));

-- name: ListWorkspaceDomains :many
SELECT * FROM workspace_domains
WHERE ((sqlc.narg(team_id)::text IS NULL AND owner_team_id IS NULL AND account_id = sqlc.narg(account_id)::text)
   OR (sqlc.narg(team_id)::text IS NOT NULL AND owner_team_id = sqlc.narg(team_id)::text)
   OR (sqlc.narg(team_id)::text IS NULL AND sqlc.narg(account_id)::text IS NULL AND account_id IS NULL))
  AND strpos(lower(hostname), lower(sqlc.arg(q)::text)) > 0
ORDER BY hostname
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountWorkspaceDomains :one
SELECT count(*) FROM workspace_domains
WHERE ((sqlc.narg(team_id)::text IS NULL AND owner_team_id IS NULL AND account_id = sqlc.narg(account_id)::text)
   OR (sqlc.narg(team_id)::text IS NOT NULL AND owner_team_id = sqlc.narg(team_id)::text)
   OR (sqlc.narg(team_id)::text IS NULL AND sqlc.narg(account_id)::text IS NULL AND account_id IS NULL));

-- The workspace domain a tunnel hostname lives under: the hostname itself, or its parent
-- (one label below the domain, which the domain's wildcard certificate covers). A verified one first, then the longest.
-- name: GetCoveringWorkspaceDomain :one
SELECT * FROM workspace_domains
WHERE hostname IN (sqlc.arg(hostname)::text, sqlc.arg(parent)::text)
  AND ((sqlc.narg(team_id)::text IS NULL AND owner_team_id IS NULL AND account_id = sqlc.arg(account_id)::text)
    OR (sqlc.narg(team_id)::text IS NOT NULL AND owner_team_id = sqlc.narg(team_id)::text))
ORDER BY ownership_state = 'verified' DESC, length(hostname) DESC
LIMIT 1;

-- challenge_reference names the workspace.
-- name: GetPrivateWorkspaceDomain :one
SELECT * FROM workspace_domains WHERE challenge_reference = sqlc.arg(challenge_reference) AND purpose = 'private';

-- name: VerifiedPrivateDomainExists :one
SELECT EXISTS (SELECT 1 FROM workspace_domains WHERE hostname = sqlc.arg(hostname) AND purpose = 'private' AND verified_at IS NOT NULL);

-- name: DeleteWorkspaceDomain :execrows
DELETE FROM workspace_domains WHERE id = sqlc.arg(id);

-- name: CheckWorkspaceDomainNow :one
UPDATE workspace_domains
SET dns_next_check_at = sqlc.arg(now), verification_attempts = 0,
    certificate_retry_at = CASE WHEN certificate_state = 'failed' THEN NULL ELSE certificate_retry_at END,
    certificate_attempts = CASE WHEN certificate_state = 'failed' THEN 0 ELSE certificate_attempts END,
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id)
RETURNING *;

-- Someone looks at domains that lack a record: checked at most every retry_seconds while they do, else at the hourly pace. A domain
-- whose name server did not answer keeps that pace: looking would only wait for it again.
-- name: WatchWorkspaceDomains :exec
UPDATE workspace_domains
SET dns_next_check_at = greatest(sqlc.arg(now)::timestamptz, dns_last_checked_at + make_interval(secs => sqlc.arg(retry_seconds)::float8))
WHERE id = ANY(sqlc.arg(ids)::text[]) AND ownership_state = 'verified' AND dns_failure_code IS NULL
  AND dns_next_check_at > greatest(sqlc.arg(now)::timestamptz, dns_last_checked_at + make_interval(secs => sqlc.arg(retry_seconds)::float8));

-- name: ListDueWorkspaceDomainDNS :many
SELECT * FROM workspace_domains
WHERE dns_next_check_at <= sqlc.arg(now)
ORDER BY dns_next_check_at, id
LIMIT sqlc.arg(row_limit);

-- A private domain that failed for good is no longer given to the workspace's computers (workspace.Service.List).
-- name: ApplyWorkspaceDomainDNSObservation :exec
UPDATE workspace_domains
SET ownership_state = sqlc.arg(ownership_state),
    dns_failure_code = sqlc.narg(dns_failure_code),
    observed_records = sqlc.arg(observed_records)::jsonb,
    dns_last_checked_at = sqlc.arg(now),
    dns_next_check_at = sqlc.arg(next_check_at),
    private_ready = sqlc.arg(private_ready),
    verification_attempts = CASE WHEN sqlc.arg(ownership_state) = 'verified' THEN 0 ELSE verification_attempts + 1 END,
    verified_at = CASE WHEN sqlc.arg(ownership_state) = 'verified' THEN coalesce(verified_at, sqlc.arg(now))
                       WHEN sqlc.arg(ownership_state) = 'failed' AND purpose = 'private' THEN NULL ELSE verified_at END,
    updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- name: ListDueWorkspaceDomainCertificates :many
SELECT * FROM workspace_domains
WHERE ownership_state = 'verified' AND purpose = 'tunnels'
  AND (certificate_retry_at IS NULL OR certificate_retry_at <= sqlc.arg(now))
  AND (certificate_expires_at IS NULL OR certificate_renewal_at <= sqlc.arg(now))
ORDER BY certificate_renewal_at NULLS FIRST, id
LIMIT sqlc.arg(row_limit);

-- name: ListWorkspaceDomainsToPlanRenewal :many
SELECT * FROM workspace_domains
WHERE ownership_state = 'verified' AND certificate_expires_at IS NOT NULL
  AND (certificate_renewal_check_at IS NULL OR certificate_renewal_check_at <= sqlc.arg(now))
ORDER BY certificate_renewal_check_at NULLS FIRST, id
LIMIT sqlc.arg(row_limit);

-- Only the certificate that was asked about: a renewal finishing meanwhile wins.
-- name: SetWorkspaceDomainRenewalPlan :exec
UPDATE workspace_domains
SET certificate_renewal_at = coalesce(sqlc.narg(renewal_at), certificate_renewal_at), certificate_renewal_check_at = sqlc.arg(check_at)
WHERE id = sqlc.arg(id) AND certificate_fingerprint = sqlc.arg(certificate_fingerprint);

-- name: GetWorkspaceDomainCertificateExpiry :one
SELECT certificate_expires_at FROM workspace_domains WHERE id = sqlc.arg(id);

-- name: StoreWorkspaceDomainCertificate :execrows
UPDATE workspace_domains
SET certificate_state = 'ready', certificate_failure_code = NULL, certificate_attempts = 0, certificate_retry_at = NULL,
    master_key_reference = sqlc.arg(master_key_reference), certificate_ciphertext = sqlc.arg(certificate_ciphertext),
    private_key_ciphertext = sqlc.arg(private_key_ciphertext), certificate_fingerprint = sqlc.arg(certificate_fingerprint),
    certificate_expires_at = sqlc.arg(certificate_expires_at), certificate_renewal_at = sqlc.arg(certificate_renewal_at),
    certificate_renewal_check_at = NULL, updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id) AND ownership_state = 'verified' AND purpose = 'tunnels';

-- A failure keeps the last good certificate: only a domain without one shows failed.
-- name: MarkWorkspaceDomainCertificateFailure :exec
UPDATE workspace_domains
SET certificate_state = CASE WHEN certificate_ciphertext IS NULL THEN 'failed' ELSE certificate_state END,
    certificate_failure_code = sqlc.arg(failure_code), certificate_attempts = certificate_attempts + 1,
    certificate_retry_at = sqlc.arg(retry_at), updated_at = sqlc.arg(now)
WHERE id = sqlc.arg(id);

-- The tunnels that use a workspace domain's hostnames.
-- name: ListWorkspaceDomainUses :many
SELECT 'tunnel'::text AS kind, d.workspace_domain_id::text AS workspace_domain_id, d.id AS domain_id, d.hostname,
       t.id AS resource_id, t.name AS resource_name, d.certificate_state, d.created_at
FROM tunnel_domains d JOIN tunnels t ON t.id = d.tunnel_id
WHERE d.workspace_domain_id = ANY(sqlc.arg(ids)::text[]) AND d.deleted_at IS NULL AND t.desired_state <> 'deleted'
UNION ALL
-- a TCP or UDP tunnel on own nodes, at the region's name under the domain
SELECT 'tunnel', e.domain_id, '', rtrim(replace(coalesce(t.entry_region, ''), '_', '-'), '-') || '.' || w.hostname, t.id, t.name, '', t.created_at
FROM tunnel_entry_domains e JOIN tunnels t ON t.id = e.tunnel_id JOIN workspace_domains w ON w.id = e.domain_id
WHERE e.domain_id = ANY(sqlc.arg(ids)::text[]) AND t.deleted_at IS NULL
ORDER BY 2, 4, 8, 3;

-- name: ListVerifiedWorkspaceDomainIDs :many
SELECT id FROM workspace_domains WHERE id = ANY(sqlc.arg(ids)::text[]) AND ownership_state = 'verified' AND purpose = 'tunnels';
