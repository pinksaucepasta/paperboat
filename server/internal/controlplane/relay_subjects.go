package controlplane

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
)

// relayFirstGeneration is the lowest grant generation: grants are minted at a configuration generation of at least 1,
// so a revocation floor of 1 or less cuts nothing and is never sent.
const relayFirstGeneration = 1

// relayQueryer is the query surface of the revocation passes; a test counts their statements through it.
type relayQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// relaySubjectSet is a relay's full subject list in the form the revocation queries read it.
type relaySubjectSet struct {
	digest string
	list   []relaySubject
	json   string // the list as a JSON array, the revocation queries' input
}

// newRelaySubjectSet canonicalizes a full list and digests it as relaySubjectsDigest defines.
func newRelaySubjectSet(subjects []relaySubject) (relaySubjectSet, error) {
	if subjects == nil {
		subjects = []relaySubject{}
	}
	data, err := json.Marshal(subjects)
	if err != nil {
		return relaySubjectSet{}, err
	}
	return relaySubjectSet{digest: relaySubjectsDigest(subjects), list: subjects, json: string(data)}, nil
}

// relaySubjectsDigest is the digest a relay sends as subjects_digest: lowercase hex SHA-256 of the lines
// "account_id\x00endpoint_id\n" for the subjects, sorted as strings. Membership only: grant generations change on
// every peer-network refresh, so they are not part of the digest. Identifiers never contain NUL or newline
// (checked on observation), so the lines are unambiguous.
func relaySubjectsDigest(subjects []relaySubject) string {
	lines := make([]string, len(subjects))
	for i, subject := range subjects {
		lines[i] = subject.AccountID + "\x00" + subject.EndpointID + "\n"
	}
	slices.Sort(lines)
	h := sha256.New()
	for _, line := range lines {
		_, _ = io.WriteString(h, line)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func validRelaySubjectsDigest(digest string) bool {
	if len(digest) != sha256.Size*2 {
		return false
	}
	for _, c := range digest {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// relayObservedSubjects is the subject list an observation is judged against. A digest-only observation uses
// the list stored for the node's current generation and epoch when its digest matches; otherwise it asks for the
// full list (required) and changes nothing. A full list is checked against the digest when one is sent, and
// stored under it when it differs from the stored one. A full list without a digest (an older relay) is only used.
func relayObservedSubjects(ctx context.Context, tx *sql.Tx, in relayNodeObservation) (set relaySubjectSet, required bool, err error) {
	if in.Subjects == nil && in.SubjectsDigest != "" {
		stored, found, err := storedRelaySubjects(ctx, tx, in.NodeID, in.ProcessEpoch, in.Generation)
		if err != nil {
			return relaySubjectSet{}, false, err
		}
		if !found || stored.digest != in.SubjectsDigest {
			return relaySubjectSet{}, true, nil
		}
		return stored, false, nil
	}
	set, err = newRelaySubjectSet(in.Subjects)
	if err != nil {
		return relaySubjectSet{}, false, err
	}
	if in.SubjectsDigest != "" {
		if set.digest != in.SubjectsDigest {
			return relaySubjectSet{}, false, invalidUsage("relay_subjects.go:digest")
		}
		if err := storeRelaySubjects(ctx, tx, in.NodeID, in.ProcessEpoch, in.Generation, set); err != nil {
			return relaySubjectSet{}, false, err
		}
	}
	return set, false, nil
}

// storedRelaySubjects loads the list stored for a node's generation and epoch, if any.
func storedRelaySubjects(ctx context.Context, tx *sql.Tx, node, epoch string, generation int64) (relaySubjectSet, bool, error) {
	var set relaySubjectSet
	err := tx.QueryRowContext(ctx, `SELECT digest,subjects::text FROM paperboat.relay_subject_sets WHERE node_id=$1 AND process_epoch=$2 AND node_generation=$3`, node, epoch, generation).Scan(&set.digest, &set.json)
	if errors.Is(err, sql.ErrNoRows) {
		return relaySubjectSet{}, false, nil
	}
	if err != nil {
		return relaySubjectSet{}, false, err
	}
	if err := json.Unmarshal([]byte(set.json), &set.list); err != nil {
		return relaySubjectSet{}, false, err
	}
	return set, true, nil
}

// storeRelaySubjects keeps the set as the node's list for its current generation and epoch and drops the lists of
// its other generations and epochs, so the table holds at most one list per node. An unchanged list is not rewritten.
func storeRelaySubjects(ctx context.Context, tx *sql.Tx, node, epoch string, generation int64, set relaySubjectSet) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM paperboat.relay_subject_sets WHERE node_id=$1 AND (process_epoch<>$2 OR node_generation<>$3)`, node, epoch, generation); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO paperboat.relay_subject_sets(node_id,process_epoch,node_generation,digest,subjects) VALUES($1,$2,$3,$4,$5::jsonb) ON CONFLICT (node_id,process_epoch,node_generation) DO UPDATE SET digest=EXCLUDED.digest,subjects=EXCLUDED.subjects,stored_at=now() WHERE paperboat.relay_subject_sets.digest<>EXCLUDED.digest`, node, epoch, generation, set.digest, set.json)
	return err
}

// relayFloor is the first grant generation the relays accept from identity n: its relay revocation generation, or one
// above every grant it holds once a team they depend on is lost (relay_teams, migration 1024). A login in use renews
// within 25 minutes, so one whose team sign-in or team plan merely ran out keeps its connections until it has its next grant.
const relayFloor = `CASE WHEN n.relay_teams<>'{}' AND paperboat.relay_team_lost(n.user_id,n.endpoint_id,n.relay_teams,'30 minutes')
 THEN greatest(n.config_generation,n.relay_revocation_generation)+1 ELSE n.relay_revocation_generation END`

// eligibleSubjects are the rows of s that may use the relay $1.
const eligibleSubjects = `SELECT e.account_id,e.endpoint_id FROM (SELECT array_agg(account_id) AS accounts,array_agg(endpoint_id) AS endpoints FROM s) l CROSS JOIN LATERAL paperboat.relay_eligible_subjects_v1($1,l.accounts,l.endpoints) e`

// relayRevocationsByGeneration serves a relay that sent generations with its list (no subjects_digest): one query
// for the whole list, revoking a subject at its identity's relay revocation generation when that is above the
// subject's generation, or at generation+1 when no identity is eligible for this node's pool.
func relayRevocationsByGeneration(ctx context.Context, q relayQueryer, node string, set relaySubjectSet) ([]relayRevocation, error) {
	revoked := []relayRevocation{}
	rows, err := q.QueryContext(ctx, `WITH s AS MATERIALIZED (SELECT * FROM jsonb_to_recordset($2::jsonb) AS s(account_id text,endpoint_id text,generation bigint)),
 eligible AS MATERIALIZED (`+eligibleSubjects+`)
 SELECT account_id,endpoint_id,floor FROM (SELECT s.account_id,s.endpoint_id,s.generation,coalesce(`+relayFloor+`,s.generation+1) AS floor FROM s LEFT JOIN paperboat.peer_network_identities n ON n.user_id=s.account_id AND n.endpoint_id=s.endpoint_id AND (s.account_id,s.endpoint_id) IN (SELECT account_id,endpoint_id FROM eligible)) f WHERE floor>generation ORDER BY account_id,endpoint_id`, node, set.json)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var revocation relayRevocation
		if err := rows.Scan(&revocation.AccountID, &revocation.EndpointID, &revocation.Generation); err != nil {
			return nil, err
		}
		revoked = append(revoked, revocation)
	}
	return revoked, rows.Err()
}

// relayMinGenerations serves a digest relay whose members carry no generation: one query over the whole membership
// gives each member the first grant generation still valid for it (min_generation). An eligible identity's relay
// revocation generation is that floor. An identity no longer eligible for this node's pool is cut at its
// configuration or relay revocation generation +1, whichever is higher: above every grant minted for it (a
// grant may carry the revocation generation, which can exceed the configuration generation). A member with no identity is cut at the largest
// generation. Only members above relayFirstGeneration are listed; the rest have nothing to revoke.
func relayMinGenerations(ctx context.Context, q relayQueryer, node string, set relaySubjectSet) ([]relayRevocation, error) {
	revoked := []relayRevocation{}
	rows, err := q.QueryContext(ctx, `WITH s AS MATERIALIZED (SELECT account_id,endpoint_id FROM jsonb_to_recordset($2::jsonb) AS s(account_id text,endpoint_id text)),
 eligible AS MATERIALIZED (`+eligibleSubjects+`)
 SELECT q.account_id,q.endpoint_id,q.min_generation FROM (SELECT s.account_id,s.endpoint_id,CASE WHEN n.user_id IS NULL THEN $3::bigint WHEN (s.account_id,s.endpoint_id) IN (SELECT account_id,endpoint_id FROM eligible) THEN `+relayFloor+` ELSE greatest(n.config_generation,n.relay_revocation_generation)+1 END AS min_generation FROM s LEFT JOIN paperboat.peer_network_identities n ON n.user_id=s.account_id AND n.endpoint_id=s.endpoint_id) q WHERE q.min_generation>$4 ORDER BY q.account_id,q.endpoint_id`, node, set.json, int64(math.MaxInt64), int64(relayFirstGeneration))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var revocation relayRevocation
		if err := rows.Scan(&revocation.AccountID, &revocation.EndpointID, &revocation.MinGeneration); err != nil {
			return nil, err
		}
		revoked = append(revoked, revocation)
	}
	return revoked, rows.Err()
}
