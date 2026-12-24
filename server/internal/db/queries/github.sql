-- name: UpsertGitHubAccount :execrows
-- No row changes when the account is connected to somebody else.
INSERT INTO github_accounts
	(account_id, user_id, login, token_ciphertext, refresh_token_ciphertext, scopes, expires_at, refresh_expires_at)
VALUES (sqlc.arg(account_id), sqlc.arg(user_id), sqlc.arg(login), sqlc.arg(token_ciphertext), sqlc.arg(refresh_token_ciphertext), sqlc.arg(scopes), sqlc.narg(expires_at), sqlc.narg(refresh_expires_at))
ON CONFLICT (account_id) DO UPDATE SET
	login = EXCLUDED.login,
	token_ciphertext = EXCLUDED.token_ciphertext,
	refresh_token_ciphertext = EXCLUDED.refresh_token_ciphertext,
	scopes = EXCLUDED.scopes,
	expires_at = EXCLUDED.expires_at,
	refresh_expires_at = EXCLUDED.refresh_expires_at,
	last_validated_at = now(),
	updated_at = now()
WHERE github_accounts.user_id = EXCLUDED.user_id;

-- name: ListGitHubAccounts :many
SELECT account_id, login, scopes, last_validated_at FROM github_accounts
WHERE user_id = $1 ORDER BY created_at, account_id;

-- name: GetGitHubAccountToken :one
SELECT login, token_ciphertext, scopes, expires_at FROM github_accounts
WHERE user_id = $1 AND account_id = $2;

-- name: RenameGitHubAccount :exec
UPDATE github_accounts SET login = $3, updated_at = now() WHERE user_id = $1 AND account_id = $2;

-- name: DeleteGitHubAccount :execrows
DELETE FROM github_accounts WHERE user_id = $1 AND account_id = $2;

-- name: GetGitHubAccountRepositoryInUse :one
-- A repository some machine syncs with through this account.
SELECT r.display_name FROM control_config_repositories r
WHERE r.owner_user_id = sqlc.arg(user_id) AND r.provider = 'github' AND r.provider_account_id = sqlc.arg(account_id)::text AND r.state = 'active'
 AND EXISTS (SELECT 1 FROM control_config_assignments a WHERE a.revoked_at IS NULL AND (a.repository_id = r.id OR a.push_repository_id = r.id))
ORDER BY r.display_name, r.id LIMIT 1;

-- name: DisconnectGitHubAccountRepositories :exec
UPDATE control_config_repositories
SET state = 'disconnected', disconnected_at = now(), version = version + 1, updated_at = now()
WHERE owner_user_id = sqlc.arg(user_id) AND provider = 'github' AND provider_account_id = sqlc.arg(account_id)::text AND state = 'active';

-- name: GetGitHubConfigRepoStatus :one
SELECT split_part(display_name,'/',1)::text AS owner, split_part(display_name,'/',2)::text AS name, default_branch FROM control_config_repositories
WHERE owner_user_id = $1 AND provider='github' AND provisioned_at IS NOT NULL AND state='active'
ORDER BY provisioned_at DESC,id LIMIT 1;

-- name: UpsertGitHubProvisioningAttempt :exec
INSERT INTO github_repo_provisioning_attempts (user_id, idempotency_key, state, repo_owner, repo_name, last_error, attempts, created_at, updated_at)
VALUES (sqlc.arg(user_id), sqlc.arg(idempotency_key), sqlc.arg(state), sqlc.arg(repo_owner), sqlc.arg(repo_name), sqlc.arg(last_error), 1, now(), now())
ON CONFLICT (user_id,idempotency_key) DO UPDATE SET
 state=EXCLUDED.state,repo_owner=EXCLUDED.repo_owner,repo_name=EXCLUDED.repo_name,
 last_error=EXCLUDED.last_error,attempts=github_repo_provisioning_attempts.attempts+1,updated_at=now();

-- name: UpsertGitHubConfigRepository :one
INSERT INTO control_config_repositories
 (id,owner_user_id,provider,external_ref,display_name,provider_account_id,external_repository_id,clone_url,publish_url,default_branch,authorization_ref,credential_capability,provisioned_at)
VALUES (sqlc.arg(id),sqlc.arg(user_id),'github',sqlc.arg(provider_repo_id),sqlc.arg(display_name),sqlc.arg(account_id)::text,sqlc.arg(provider_repo_id),sqlc.arg(clone_url),sqlc.arg(clone_url),sqlc.arg(default_branch),sqlc.arg(authorization_ref),'provider_user_repository',now())
ON CONFLICT (owner_user_id,provider,external_ref) DO UPDATE SET
 display_name=EXCLUDED.display_name,provider_account_id=EXCLUDED.provider_account_id,external_repository_id=EXCLUDED.external_repository_id,
 clone_url=EXCLUDED.clone_url,publish_url=EXCLUDED.publish_url,default_branch=EXCLUDED.default_branch,authorization_ref=EXCLUDED.authorization_ref,
 credential_capability=EXCLUDED.credential_capability,provisioned_at=now(),state='active',disconnected_at=NULL,
 updated_at=now(),version=control_config_repositories.version+1
RETURNING id;

-- name: MarkGitHubProvisioningSucceeded :exec
UPDATE github_repo_provisioning_attempts SET state='succeeded',updated_at=now()
WHERE user_id=sqlc.arg(user_id) AND idempotency_key=sqlc.arg(idempotency_key);
