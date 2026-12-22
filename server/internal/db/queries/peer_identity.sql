-- name: GetMachineEnrollmentClientSession :one
SELECT user_id FROM cli_client_sessions
WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id)
  AND state = 'active' AND revoked_at IS NULL
FOR UPDATE;

-- name: GetMachineForPeerEnrollment :one
SELECT m.id, m.user_id, m.installation_generation
FROM user_machines AS m
JOIN users AS u ON u.id = m.user_id AND u.status = 'active'
JOIN control_environments AS e ON e.id = m.environment_id
  AND e.owner_user_id = m.user_id AND e.desired_state = 'active' AND e.revoked_at IS NULL
WHERE m.id = sqlc.arg(machine_id) AND m.user_id = sqlc.arg(user_id)
  AND m.installation_generation = sqlc.arg(installation_generation)
  AND m.state IN ('online', 'offline')
  AND m.seat_state = 'occupied'
  AND m.revoked_at IS NULL AND m.deleted_at IS NULL
FOR UPDATE OF m, u, e;

-- name: ListActivePeerTransportSigners :many
SELECT DISTINCT certificate.key_id, certificate.signer_public_key
FROM peer_endpoint_certificates AS certificate
JOIN users AS account ON account.id = certificate.user_id AND account.status = 'active'
WHERE certificate.user_id = sqlc.arg(user_id)
  AND certificate.revoked_at IS NULL
  AND certificate.issued_at <= sqlc.arg(now)
  AND certificate.expires_at > sqlc.arg(now)
  AND (
    (certificate.role = 'cli' AND EXISTS (
      SELECT 1 FROM cli_client_sessions AS session
      WHERE session.id = certificate.endpoint_id AND session.user_id = certificate.user_id
        AND session.state = 'active' AND session.revoked_at IS NULL
        -- A session that can no longer refresh is over (the refresh lifetime is the idle expiry);
        -- its key must not keep growing the trust set every machine stores.
        AND EXISTS (
          SELECT 1 FROM cli_refresh_tokens AS refresh
          WHERE refresh.cli_client_session_id = session.id AND refresh.state = 'active'
            AND refresh.revoked_at IS NULL AND refresh.expires_at > sqlc.arg(now)
        )
    ))
    OR (certificate.role = 'machine' AND EXISTS (
      SELECT 1 FROM user_machines AS machine
      JOIN control_environments AS environment ON environment.id = machine.environment_id
        AND environment.owner_user_id = machine.user_id
        AND environment.desired_state = 'active' AND environment.revoked_at IS NULL
      WHERE machine.id = certificate.endpoint_id AND machine.user_id = certificate.user_id
        AND machine.installation_generation = certificate.generation
        AND machine.state IN ('online', 'offline')
        AND machine.seat_state = 'occupied'
        AND machine.revoked_at IS NULL AND machine.deleted_at IS NULL
    ))
  )
ORDER BY certificate.key_id;

-- name: CreatePeerEndpointCertificate :one
INSERT INTO peer_endpoint_certificates
  (fingerprint, user_id, key_id, endpoint_id, role, generation, serial, certificate,
   quic_public_key, signer_public_key, issued_at, expires_at)
VALUES
  (sqlc.arg(fingerprint), sqlc.arg(user_id), sqlc.arg(key_id), sqlc.arg(endpoint_id), sqlc.arg(role),
   sqlc.arg(generation), sqlc.arg(serial), sqlc.arg(certificate),
   sqlc.arg(quic_public_key), sqlc.arg(signer_public_key), sqlc.arg(issued_at), sqlc.arg(expires_at))
ON CONFLICT DO NOTHING
RETURNING *;

-- name: GetPeerEndpointCertificateByFingerprint :one
SELECT * FROM peer_endpoint_certificates
WHERE fingerprint = sqlc.arg(fingerprint);

-- name: GetActivePeerEndpointCertificateForUpdate :one
SELECT certificate.* FROM peer_endpoint_certificates certificate
WHERE certificate.user_id = sqlc.arg(user_id)
  AND certificate.endpoint_id = sqlc.arg(endpoint_id)
  AND certificate.generation = sqlc.arg(generation)
  AND certificate.revoked_at IS NULL
  AND certificate.issued_at <= sqlc.arg(now)
  AND certificate.expires_at > sqlc.arg(now)
FOR UPDATE OF certificate;

-- name: RevokeSupersededPeerEndpointCertificates :execrows
UPDATE peer_endpoint_certificates
SET revoked_at = sqlc.arg(now), revocation_reason = 'certificate_superseded'
WHERE user_id = sqlc.arg(user_id) AND endpoint_id = sqlc.arg(endpoint_id)
  AND (generation < sqlc.arg(generation) OR
       (generation = sqlc.arg(generation) AND serial < sqlc.arg(serial)))
  AND revoked_at IS NULL;

-- name: GetPeerEndpointCertificateOperationForUpdate :one
SELECT * FROM peer_endpoint_certificate_operations
WHERE operation_id = sqlc.arg(operation_id)
FOR UPDATE;

-- name: CreatePeerEndpointCertificateOperation :one
INSERT INTO peer_endpoint_certificate_operations
  (operation_id, user_id, request_hash, certificate_fingerprint, created_at)
VALUES
  (sqlc.arg(operation_id), sqlc.arg(user_id), sqlc.arg(request_hash),
   sqlc.arg(certificate_fingerprint), sqlc.arg(created_at))
RETURNING *;
