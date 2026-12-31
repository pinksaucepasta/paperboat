package peersessions

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
	"github.com/pinksaucepasta/paperboat/shared/relaylimits"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/keyedlock"
	"golang.org/x/crypto/curve25519"
)

// accessGrantsQuery is every access an endpoint ($2 of account $1) has open, in one round trip: access sessions, inspectors,
// config compares and recording replays from the CLI. A replay (recordings.admitNativeTx) reaches the machine until the
// viewer's latest ticket for the recording expires, while the account may still replay there; like a config compare's,
// its scope's resource is what the ticket is for. The functions keep their plans across requests.
const accessGrantsQuery = `SELECT kind,id,cli,machine,cli_account,machine_account,expiry,granted,terminal_session,session_role FROM (
 SELECT 1 AS part,'machine_access' AS kind,a.* FROM paperboat.peer_network_access_sessions($1,$2,$3,$4) WITH ORDINALITY a(id,cli,machine,cli_account,machine_account,expiry,granted,terminal_session,session_role,n)
 UNION ALL SELECT 2,'inspector',i.id,i.cli,i.machine,i.cli_account,i.machine_account,i.expiry,NULL,'','',i.n FROM paperboat.peer_network_inspector_admissions($2,$1,$3,$5) WITH ORDINALITY i(id,cli,machine,cli_account,machine_account,expiry,n)
 UNION ALL SELECT 3,'config_compare',c.id,c.cli,c.machine,c.cli_account,c.machine_account,c.expiry,NULL,'','',c.n FROM paperboat.peer_network_config_compares($1,$2,$3,$6) WITH ORDINALITY c(id,cli,machine,cli_account,machine_account,expiry,n)
 UNION ALL SELECT 4,'recording',r.id,r.cli,r.machine,r.cli_account,r.machine_account,r.expiry,NULL,'','',r.n FROM paperboat.peer_network_recording_admissions($2,$1,$3,$7) WITH ORDINALITY r(id,cli,machine,cli_account,machine_account,expiry,n)) g
 ORDER BY part,n`

// networkConfigLimit bounds one signed configuration or regional candidate token (a relay grant has its own,
// smaller bound, peernetwork.MaxGrantBytes);
// it is the client's bound (shared/peernetwork), so a configuration the server signs is one the
// CLI accepts.
const networkConfigLimit = peernetwork.MaxConfigurationBytes

// maximumAccountEndpoints is the stated product maximum of endpoints in one account, shared
// with the CLI's trusted-key and configuration bounds.
const maximumAccountEndpoints = peernetwork.MaxEndpoints

type NetworkRegistration struct {
	OperationID                                                    string
	UserID, EndpointID, Role, MachineID                            string
	EndpointGeneration, MachineGeneration, ExpectedKeyGeneration   int64
	WireGuardPublicKey, DiscoPublicKey, QUICCertificateFingerprint []byte
}
type NetworkRegistrationResult struct {
	KeyGeneration  int64  `json:"key_generation"`
	VirtualAddress string `json:"virtual_address"`
}
type NetworkConfigRequest struct {
	OperationID, UserID, EndpointID string
	AdmittedScopes                  []AdmittedScope
	// Endpoints are the engine's own candidate endpoints (ip:port); nil when the request reports none.
	Endpoints []string
	// HomeRelay is the node id of the regional relay a machine is homed on; empty when it is homed on none, which clears
	// the stored one. Only an eligible relay of the account is stored (endpointsUpdate).
	HomeRelay string
	// Authority is AuthorityUntilRevoked when the daemon keeps verified peer state until it is revoked; empty for
	// daemons that let every scope end with the document.
	Authority string
	// BaseGeneration is the generation of the configuration the endpoint holds (0: none); when this replica sent it,
	// the answer is a delta from it.
	BaseGeneration uint64
	// CapVersion is the capability version (shared/capver) the requesting client sent; 0 when it sent none. The signed
	// document omits every field newer than it (peernetwork.Configuration.ForCapVersion).
	CapVersion int
}

// AuthorityUntilRevoked is the peer-state contract of PLAN 3b "offline-capable authority". A daemon that asks for it
// receives machine_network scopes without an expiry (expires_at 0: until a newer state removes the peer, the host
// revocation document or the peer certificate's own expiry ends it, F21-01) and, on a host, one machine_access
// "accept" scope per capability each peer's account may start offline, with expires_at 0, resource_id the host's
// machine id and resource_generation the deciding policy version (F21-11). Other daemons get the earlier shape.
const AuthorityUntilRevoked = "until_revoked_v1"

type NetworkConfigResult struct {
	// Exactly one of Configuration (the signed token), ConfigurationDelta (its changes from BaseGeneration) and
	// Unchanged (the endpoint's BaseGeneration configuration, candidates and grants stand; nothing signed) is set.
	Unchanged          bool                            `json:"unchanged,omitempty"`
	Configuration      string                          `json:"configuration,omitempty"`
	ConfigurationDelta *peernetwork.ConfigurationDelta `json:"configuration_delta,omitempty"`
	CandidateSet       string                          `json:"candidate_set"`
	RelayGrants        []string                        `json:"relay_grants"`
}

// dbConn is where a step of a configuration runs: one connection held for the request's steps in a row, or the pool. On a
// busy server every connection taken from the pool is a wait of its own, and one build took six.
type dbConn interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// onConn runs use on one connection of the pool.
func (s *NetworkService) onConn(ctx context.Context, use func(*sql.Conn) error) error {
	conn, err := s.store.SQL().Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return use(conn)
}

type NetworkService struct {
	endpointBuilds keyedlock.Locks
	basisBuilds    keyedlock.Locks
	policyBuilds   keyedlock.Locks // buildsPerAccount
	store          *db.DB
	signer         interface {
		SignNetworkConfiguration(peernetwork.Configuration) (string, error)
		SignRegionalCandidates(peernetwork.RegionalCandidates) (string, error)
		SignRelayGrant(peernetwork.RelayGrant) (string, error)
	}
	issuer string
	now    func() time.Time
	// The in-memory policy documents (policy_cache.go) and their LISTEN session; relay nodes per account (relay_nodes.go).
	cache        *policyCache
	policyListen sync.Mutex
	policyConn   *pgx.Conn
	nodes        relayNodeCache
	// policySync, when set (tests), runs before a cached document is read: it waits until the listener has seen
	// every notification committed so far, so a test reads its own writes.
	policySync func(context.Context) error
	// What each endpoint was last sent, for delta answers (sent_configurations.go).
	sent sentConfigurations
	// Each account's mesh as of its latest mesh_seq read here (mesh_cache.go).
	mesh meshCache
	// ownRelays: every relay is announced as the account's own (UseOwnRelays).
	ownRelays bool
}

// UseOwnRelays says that every relay belongs to whoever runs the server, so an Unlimited file transfer may cross any of them.
func (s *NetworkService) UseOwnRelays() { s.ownRelays = true }

func NewNetworkService(store *db.DB, signer interface {
	SignNetworkConfiguration(peernetwork.Configuration) (string, error)
	SignRegionalCandidates(peernetwork.RegionalCandidates) (string, error)
	SignRelayGrant(peernetwork.RelayGrant) (string, error)
}, issuer string) (*NetworkService, error) {
	if store == nil || signer == nil || issuer == "" {
		return nil, ErrInvalid
	}
	return &NetworkService{store: store, signer: signer, issuer: issuer, now: time.Now, cache: newPolicyCache(),
		policyBuilds: keyedlock.Locks{Slots: buildsPerAccount}}, nil
}

// Register records a peer endpoint registration. Its serializable transaction is replayed after a
// serialization failure, so a concurrent write (or two servers during a rollout) is not a 503.
func (s *NetworkService) Register(ctx context.Context, in NetworkRegistration) (NetworkRegistrationResult, error) {
	var out NetworkRegistrationResult
	err := db.RetrySerializable(ctx, func() (e error) {
		out, e = s.registerAttempt(ctx, in)
		return e
	})
	return out, err
}

func (s *NetworkService) registerAttempt(ctx context.Context, in NetworkRegistration) (NetworkRegistrationResult, error) {
	if ctx == nil || !bounded(in.OperationID, 8, 128) || !bounded(in.UserID, 1, 256) || !bounded(in.EndpointID, 1, 128) || !validWireGuardPublicKey(in.WireGuardPublicKey) || !validWireGuardPublicKey(in.DiscoPublicKey) || len(in.QUICCertificateFingerprint) != 32 || in.ExpectedKeyGeneration < 0 || (in.Role != peernetwork.RoleCLI && in.Role != peernetwork.RoleMachine) {
		return NetworkRegistrationResult{}, ErrInvalid
	}
	if in.Role == peernetwork.RoleCLI && (in.MachineID != "" || in.MachineGeneration != 0) || in.Role == peernetwork.RoleMachine && (in.MachineID != in.EndpointID || in.MachineGeneration < 1) {
		return NetworkRegistrationResult{}, ErrInvalid
	}
	hash := sha256.Sum256([]byte(in.UserID + "\x00" + in.EndpointID + "\x00" + in.Role + "\x00" + fmt.Sprint(in.EndpointGeneration) + "\x00" + fmt.Sprint(in.MachineGeneration) + "\x00" + fmt.Sprint(in.ExpectedKeyGeneration) + "\x00" + base64.RawURLEncoding.EncodeToString(in.WireGuardPublicKey) + "\x00" + base64.RawURLEncoding.EncodeToString(in.DiscoPublicKey) + "\x00" + hex.EncodeToString(in.QUICCertificateFingerprint)))
	tx, err := db.BeginSerializable(ctx, s.store.SQL())
	if err != nil {
		return NetworkRegistrationResult{}, err
	}
	defer tx.Rollback()
	now := s.now().UTC()
	var certRole, certEndpoint string
	var certGeneration int64
	err = tx.QueryRowContext(ctx, `SELECT c.role,c.endpoint_id,c.generation FROM paperboat.peer_endpoint_certificates c WHERE c.user_id=$1 AND c.fingerprint=$2 AND c.revoked_at IS NULL AND c.issued_at<=$3 AND c.expires_at>$3`, in.UserID, in.QUICCertificateFingerprint, now).Scan(&certRole, &certEndpoint, &certGeneration)
	if err == sql.ErrNoRows || err == nil && (certRole != in.Role || certEndpoint != in.EndpointID || certGeneration != in.EndpointGeneration) {
		return NetworkRegistrationResult{}, ErrDenied
	}
	if err != nil {
		return NetworkRegistrationResult{}, err
	}
	if in.Role == peernetwork.RoleCLI {
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.cli_client_sessions c JOIN paperboat.users u ON u.id=c.user_id AND u.status='active' WHERE c.id=$1 AND c.user_id=$2 AND c.state='active' AND c.revoked_at IS NULL)`, in.EndpointID, in.UserID).Scan(&active)
		if err != nil {
			return NetworkRegistrationResult{}, err
		}
		if !active {
			return NetworkRegistrationResult{}, ErrDenied
		}
	} else {
		var generation int64
		err = tx.QueryRowContext(ctx, `SELECT m.installation_generation FROM paperboat.user_machines m JOIN paperboat.users u ON u.id=m.user_id AND (u.status='active' OR m.owner_team_id IS NOT NULL) JOIN paperboat.control_environments e ON e.id=m.environment_id AND e.owner_user_id=m.user_id AND e.desired_state='active' AND e.revoked_at IS NULL WHERE m.id=$1 AND m.user_id=$2 AND m.state IN ('online','offline') AND m.seat_state='occupied' AND m.revoked_at IS NULL AND m.deleted_at IS NULL`, in.EndpointID, in.UserID).Scan(&generation)
		if err == sql.ErrNoRows || err == nil && generation != in.MachineGeneration {
			return NetworkRegistrationResult{}, ErrDenied
		}
		if err != nil {
			return NetworkRegistrationResult{}, err
		}
	}
	var oldHash []byte
	var replayGen int64
	err = tx.QueryRowContext(ctx, `SELECT request_hash,key_generation FROM paperboat.peer_network_registration_operations WHERE operation_id=$1`, in.OperationID).Scan(&oldHash, &replayGen)
	if err == nil {
		if !equalBytes(oldHash, hash[:]) {
			return NetworkRegistrationResult{}, ErrConflict
		}
		var address string
		if err = tx.QueryRowContext(ctx, `SELECT host(virtual_address) FROM paperboat.peer_network_identities WHERE user_id=$1 AND endpoint_id=$2 AND revoked_at IS NULL`, in.UserID, in.EndpointID).Scan(&address); err != nil {
			return NetworkRegistrationResult{}, unavailableWithCause(err)
		}
		return NetworkRegistrationResult{replayGen, address}, nil
	}
	if err != sql.ErrNoRows {
		return NetworkRegistrationResult{}, err
	}
	var currentGen int64
	var address string
	var currentWireGuard, currentDisco, currentCertificate []byte
	created := false
	err = tx.QueryRowContext(ctx, `SELECT key_generation,host(virtual_address),wireguard_public_key,disco_public_key,quic_certificate_fingerprint FROM paperboat.peer_network_identities WHERE user_id=$1 AND endpoint_id=$2 AND role=$3 AND revoked_at IS NULL FOR UPDATE`, in.UserID, in.EndpointID, in.Role).Scan(&currentGen, &address, &currentWireGuard, &currentDisco, &currentCertificate)
	if err == sql.ErrNoRows {
		if in.ExpectedKeyGeneration != 0 {
			return NetworkRegistrationResult{}, ErrConflict
		}
		created = true
		err = tx.QueryRowContext(ctx, `INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,disco_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at) VALUES($1,$2,$3,nullif($4,''),$5,$6,1,$7,$8,$9,('fd7a:115c:a1e0::'::inet + nextval('paperboat.peer_network_virtual_address_seq')), $10,$10) RETURNING key_generation,host(virtual_address)`, in.UserID, in.EndpointID, in.Role, in.MachineID, in.EndpointGeneration, in.MachineGeneration, in.WireGuardPublicKey, in.DiscoPublicKey, in.QUICCertificateFingerprint, now).Scan(&currentGen, &address)
	} else if err == nil {
		if currentGen != in.ExpectedKeyGeneration {
			return NetworkRegistrationResult{}, ErrConflict
		}
		if !equalBytes(currentWireGuard, in.WireGuardPublicKey) || !equalBytes(currentDisco, in.DiscoPublicKey) {
			currentGen++
		}
		_, err = tx.ExecContext(ctx, `UPDATE paperboat.peer_network_identities SET endpoint_generation=$1,machine_generation=$2,key_generation=$3,wireguard_public_key=$4,disco_public_key=$5,quic_certificate_fingerprint=$6,revoked_at=NULL,updated_at=$7 WHERE user_id=$8 AND endpoint_id=$9`, in.EndpointGeneration, in.MachineGeneration, currentGen, in.WireGuardPublicKey, in.DiscoPublicKey, in.QUICCertificateFingerprint, now, in.UserID, in.EndpointID)
	}
	if err != nil {
		return NetworkRegistrationResult{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO paperboat.peer_network_registration_operations(operation_id,user_id,endpoint_id,request_hash,key_generation,created_at) VALUES($1,$2,$3,$4,$5,$6)`, in.OperationID, in.UserID, in.EndpointID, hash[:], currentGen, now); err != nil {
		return NetworkRegistrationResult{}, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM paperboat.peer_network_registration_operations o WHERE o.user_id=$1 AND o.endpoint_id=$2 AND o.operation_id IN (SELECT operation_id FROM paperboat.peer_network_registration_operations WHERE user_id=$1 AND endpoint_id=$2 ORDER BY key_generation DESC,created_at DESC,operation_id DESC OFFSET 64)`, in.UserID, in.EndpointID); err != nil {
		return NetworkRegistrationResult{}, err
	}
	eventType := "network_keys.rotated"
	if created {
		eventType = "network_keys.registered"
	} else if equalBytes(currentWireGuard, in.WireGuardPublicKey) && equalBytes(currentDisco, in.DiscoPublicKey) && !equalBytes(currentCertificate, in.QUICCertificateFingerprint) {
		eventType = "network_certificate.renewed"
	}
	if err = audit.WriteSQLTx(ctx, tx, audit.Event{ID: "aud_peer_network_" + hex.EncodeToString(hash[:16]), ActorUserID: in.UserID, ActorType: audit.ActorUser, EventType: eventType, ResourceType: "peer_network_identity", ResourceID: in.EndpointID, IdempotencyKey: in.OperationID, Metadata: map[string]any{"endpoint_id": in.EndpointID, "role": in.Role, "key_generation": currentGen, "virtual_address": address}}); err != nil {
		return NetworkRegistrationResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return NetworkRegistrationResult{}, err
	}
	return NetworkRegistrationResult{currentGen, address}, nil
}

// networkBinding is an endpoint's signed identity (shared/peernetwork) with its delivered endpoints while it is
// loaded and in the mesh log (N5); on the way out they move to the peer entry (configurationClaims) and are never
// part of a signed identity.
type networkBinding struct {
	peernetwork.Binding
	Endpoints []string `json:"endpoints,omitempty"`
	// HomeRelay is the identity's reported home relay, moved to the peer entry like Endpoints.
	HomeRelay string `json:"home_relay,omitempty"`
}

// networkScope is the shared signed access scope (shared/peernetwork) the client and the relay verify.
type networkScope = peernetwork.Scope
type networkPeer struct {
	Identity networkBinding
	Scopes   []networkScope
	// teams are the workspaces the connection to the peer belongs to when it is not the endpoint's own: the team of a team's machine, or
	// the teams through which a personal machine is shared.
	teams  []string
	shared bool // the peer is a personal machine shared with teams
}

func (s *NetworkService) Configuration(ctx context.Context, in NetworkConfigRequest) (NetworkConfigResult, error) {
	// Match the database owner's bounded serializable retry policy. A failed
	// attempt is fully rolled back, including its configuration generation.
	// Wake bursts send several configuration requests for one endpoint at once;
	// built concurrently they all bump the same generation row and abort each
	// other past the retry budget. One build per endpoint at a time instead.
	started := time.Now()
	unlock, err := s.endpointBuilds.Lock(ctx, in.EndpointID)
	if err != nil {
		return NetworkConfigResult{}, err
	}
	defer unlock()
	trace := configTrace{lockWait: time.Since(started)}
	defer func() {
		// A slow request names its slow step (prod .37: >100 KB configurations averaged 700 ms; which step is unknown).
		if total := time.Since(started); total >= slowConfigLog {
			slog.Info("peer network configuration slow", "total_ms", total.Milliseconds(), "lock_wait_ms", trace.lockWait.Milliseconds(),
				"generation_ms", trace.generation.Milliseconds(), "cache_hit", trace.hit, "build_ms", trace.build.Milliseconds(),
				"sign_ms", trace.sign.Milliseconds(), "attempts", trace.attempts, "peers", trace.peers)
		}
	}()
	for attempt := 1; ; attempt++ {
		trace.attempts = attempt
		result, err := s.configuration(ctx, in, &trace)
		var pg *pgconn.PgError
		if err == nil || attempt >= 10 || !errors.As(err, &pg) || pg.Code != "40001" && pg.Code != "40P01" {
			return result, err
		}
		backoff := min(5*time.Millisecond<<min(attempt-1, 5), 200*time.Millisecond)
		half := backoff / 2
		timer := time.NewTimer(half + time.Duration(time.Now().UnixNano()%int64(half+1)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return NetworkConfigResult{}, ctx.Err()
		case <-timer.C:
		}
	}
}

// slowConfigLog is the duration past which a configuration request logs its steps.
const slowConfigLog = 250 * time.Millisecond

// configTrace is where one configuration request spent its time.
type configTrace struct {
	lockWait, generation, build, sign time.Duration
	hit                               bool
	attempts, peers                   int
}

func (s *NetworkService) configuration(ctx context.Context, in NetworkConfigRequest, trace *configTrace) (NetworkConfigResult, error) {
	if ctx == nil || !bounded(in.OperationID, 8, 128) || !bounded(in.UserID, 1, 256) || !bounded(in.EndpointID, 1, 128) || in.Authority != "" && in.Authority != AuthorityUntilRevoked {
		return NetworkConfigResult{}, ErrInvalid
	}
	live, err := admittedScopeIDs(in.AdmittedScopes)
	if err != nil {
		return NetworkConfigResult{}, err
	}

	now := s.now().UTC()
	// The configuration is built from one read-only snapshot. Serializable builds of every
	// endpoint of an account read each other's identity rows while each bumped its own, which
	// formed dependency cycles and aborted ~30% of builds past the retry budget on a 109-endpoint
	// account. The generation is allocated by its own statement below; the per-endpoint lock in
	// Configuration keeps one endpoint's generations in build order.
	// The generation is allocated first, on its own connection, so a build never holds a
	// snapshot while waiting for a second pool connection (a burst would exhaust the pool).
	var generation int64
	// The reported endpoints ride on the same row write (endpointsUpdate).
	endpoints, err := normalizeEndpoints(in.Endpoints)
	if err != nil {
		return NetworkConfigResult{}, err
	}
	if in.HomeRelay != "" && !bounded(in.HomeRelay, 1, 128) {
		return NetworkConfigResult{}, ErrInvalid
	}
	var homeRelay any
	if in.HomeRelay != "" {
		homeRelay = in.HomeRelay
	}
	// An endpoint that holds a base and reports no endpoints may be answered unchanged: its generation is bumped
	// only once its answer differs (one account change
	// woke N renewals that each bumped and re-signed; NetBird sends updates to affected peers only:
	// ref/netbird/management/server/peer.go:1594-1622).
	maybeUnchanged := in.BaseGeneration != 0 && in.Endpoints == nil
	key := policyDocKey(in, live)
	step := time.Now()
	var doc *policyDoc
	err = s.onConn(ctx, func(conn *sql.Conn) error {
		if err := markAdmittedSessions(ctx, conn, in, live["machine_access"], now); err != nil {
			return err
		}
		err := conn.QueryRowContext(ctx, endpointsUpdate, now, in.UserID, in.EndpointID, endpoints, endpointPublishInterval.Seconds(), homeRelay, !maybeUnchanged).
			Scan(&generation)
		trace.generation = time.Since(step)
		if err == sql.ErrNoRows {
			return ErrDenied
		}
		if err != nil {
			return err
		}
		if s.policySync != nil {
			if err = s.policySync(ctx); err != nil {
				return err
			}
		}
		if doc = s.cache.get(in.EndpointID, key, now); doc == nil {
			return nil
		}
		if !s.current(ctx, conn, doc) {
			doc = nil
			return nil
		}
		_, err = s.endpointRelays(ctx, conn, doc, now) // the answer reads them next, then without a connection
		return err
	})
	if err != nil {
		return NetworkConfigResult{}, err
	}
	trace.hit = doc != nil
	if doc == nil {
		step = time.Now()
		if doc, err = s.buildAndStorePolicy(ctx, in, live, key, now); err != nil {
			return NetworkConfigResult{}, err
		}
		trace.build = time.Since(step)
	}
	trace.peers = len(doc.peers)
	if len(doc.relayTeams) > 0 {
		if _, err = s.store.SQL().ExecContext(ctx, recordRelayTeams, in.UserID, in.EndpointID, doc.relayTeams); err != nil {
			return NetworkConfigResult{}, err
		}
	}
	if maybeUnchanged {
		nodes, err := s.endpointRelays(ctx, s.store.SQL(), doc, now)
		if err != nil {
			return NetworkConfigResult{}, err
		}
		nodes, peers := meetOnTeamRelays(nodes, doc)
		digest := answerDigest(configurationClaims(s.issuer, now, doc.expiry, 0, doc.self, peers, in.CapVersion), nodes, in.HomeRelay)
		if s.sent.unchanged(in.EndpointID, in.BaseGeneration, uint64(generation), digest, now) {
			return NetworkConfigResult{Unchanged: true}, nil
		}
		if err = s.store.SQL().QueryRowContext(ctx, generationBump, in.UserID, in.EndpointID, doc.relayTeams).Scan(&generation); err != nil {
			return NetworkConfigResult{}, err
		}
	}
	step = time.Now()
	defer func() { trace.sign = time.Since(step) }()
	return s.signConfiguration(ctx, in, doc, generation, now)
}

// policyDocKey is everything of the request a cached document depends on: the account, the authority shape, the
// admitted scopes.
func policyDocKey(in NetworkConfigRequest, live map[string][]string) string {
	return fmt.Sprintf("%s\x02%s\x02%t\x02%s", in.UserID, in.Authority, len(in.AdmittedScopes) > 0, liveKey(live))
}

// buildsPerAccount is how many of one account's documents a server builds at once. A change to a large account wakes all
// its endpoints together; without the bound their builds take every database connection from the other accounts. A burst
// of 150 is done as fast at 2 as at 4, 8 or without a bound, and another account's p99 is 0.13 s, 0.26 s, 1 s and 3 s.
const buildsPerAccount = 2

// buildAndStorePolicy builds the endpoint's document in one of its account's build slots and keeps it in the cache.
func (s *NetworkService) buildAndStorePolicy(ctx context.Context, in NetworkConfigRequest, live map[string][]string, key string, now time.Time) (*policyDoc, error) {
	unlock, err := s.policyBuilds.Lock(ctx, in.UserID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	start, cacheable := s.cache.begin() // before the build's snapshot: put refuses a document a later change may miss
	var doc *policyDoc
	err = s.onConn(ctx, func(conn *sql.Conn) error { // after the slot: the account's waiting builds hold no connection
		if doc, err = s.buildPolicy(ctx, conn, in, live, now); err != nil {
			return err
		}
		doc.liveKey = key
		if cacheable {
			s.cache.put(in.EndpointID, doc, start)
		}
		_, err = s.endpointRelays(ctx, conn, doc, now) // the answer reads them next, then without a connection
		return err
	})
	return doc, err
}

// buildPolicy is the policy part of an endpoint's configuration, read from one snapshot: its binding, every peer
// with its scopes, the refresh hint, and until when the result holds without a notification (policy_cache.go).
func (s *NetworkService) buildPolicy(ctx context.Context, conn dbConn, in NetworkConfigRequest, live map[string][]string, now time.Time) (*policyDoc, error) {
	untilRevoked := in.Authority == AuthorityUntilRevoked
	// Read before the snapshot opens, so the snapshot sees the shared mesh it brought up to date and no snapshot is
	// held while waiting for another endpoint's build.
	basis, err := s.accountBasis(ctx, conn, in.UserID, now)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	self, certExpiry, err := loadNetworkBinding(ctx, tx, in.UserID, in.EndpointID, now, len(in.AdmittedScopes) > 0)
	if err == sql.ErrNoRows || err == ErrUnavailable {
		return nil, ErrDenied
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, accessGrantsQuery, in.UserID, in.EndpointID, now, live["machine_access"], live["inspector"], live["config_compare"], live["recording"])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type grantRow struct {
		id, cli, machine, cliAccount, machineAccount, kind, terminalSession, terminalRole string
		expiry                                                                            time.Time
		capabilities                                                                      []string
	}
	grants := make([]grantRow, 0, 128)
	for rows.Next() {
		var g grantRow
		var rawCapabilities []byte
		if err = rows.Scan(&g.kind, &g.id, &g.cli, &g.machine, &g.cliAccount, &g.machineAccount, &g.expiry, &rawCapabilities, &g.terminalSession, &g.terminalRole); err != nil {
			return nil, unavailableWithCause(err)
		}
		if g.kind != "machine_access" {
			g.capabilities = []string{g.kind}
			grants = append(grants, g)
			continue
		}
		var storedCapabilities []string
		if err = json.Unmarshal(rawCapabilities, &storedCapabilities); err != nil {
			return nil, unavailableWithCause(err)
		}
		if g.terminalRole == "viewer" || g.terminalRole == "interactive" {
			g.capabilities = []string{"terminal"}
			grants = append(grants, g)
			continue
		}
		seenCapabilities := make(map[string]bool, len(storedCapabilities))
		for _, capability := range storedCapabilities {
			projected := capability
			switch capability {
			case "terminal", "exec", "managed_ssh", "private_access":
			case "files":
				projected = "file_transfer"
			case "tunnel_manage":
				continue
			default:
				slog.Warn("peer network authority unavailable", "site", "network.go:326")
				return nil, ErrUnavailable
			}
			if !seenCapabilities[projected] {
				seenCapabilities[projected] = true
				g.capabilities = append(g.capabilities, projected)
			}
		}
		sort.Strings(g.capabilities)
		grants = append(grants, g)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	// Work the endpoint already runs leads, so the grant and scope bounds drop the newest grants, never a running
	// stream (Linux test VM: ~3 exec grants/s pushed a held exec or terminal out after ~45 s and its scope lease closed it).
	slices.SortStableFunc(grants, func(a, b grantRow) int {
		return boolRank(slices.Contains(live[a.kind], a.id)) - boolRank(slices.Contains(live[b.kind], b.id))
	})
	grants = boundGrants(grants)
	byPeer := map[string]*networkPeer{}
	admittedPeers := map[string]bool{}
	scopes := 0
	// exp is a refresh hint, not a deadline: the endpoint keeps its last configuration in force until a newer one
	// or a revocation replaces it (Tailscale's netmap has no expiry), and machine events wake a renewal on every
	// change. It is bounded by the relay grants it travels with and by the certificates it names.
	expiry := now.Add(relaylimits.MaxGrantLifetime)
	if certExpiry.After(now) && certExpiry.Before(expiry) {
		expiry = certExpiry
	}
	for _, g := range grants {
		// Preserve expired admission scopes until explicit withdrawal. Machines
		// use their original expiry to reject new operations, not to kill work
		// already admitted under this exact access-session identity.
		if len(g.capabilities) == 0 {
			continue
		}
		peerID, peerAccount, direction := g.machine, g.machineAccount, "dial"
		if in.EndpointID == g.machine {
			peerID, peerAccount, direction = g.cli, g.cliAccount, "accept"
		}
		admitted := slices.Contains(live[g.kind], g.id)
		if admitted {
			admittedPeers[peerID] = true
		}
		p := byPeer[peerID]
		if p == nil {
			binding, peerCertExpiry, e := loadNetworkBinding(ctx, tx, peerAccount, peerID, now, admitted)
			if e == sql.ErrNoRows || e == ErrUnavailable {
				continue
			}
			if e != nil {
				return nil, e
			}
			if len(byPeer) >= maximumNetworkAccessPeers {
				continue
			}
			if peerCertExpiry.After(now) && peerCertExpiry.Before(expiry) {
				expiry = peerCertExpiry
			}
			p = &networkPeer{Identity: binding}
			byPeer[peerID] = p
		}
		for _, capability := range g.capabilities {
			if scopes >= maximumNetworkAccessScopes {
				break
			}
			p.Scopes = append(p.Scopes, networkScope{ResourceKind: g.kind, ResourceID: g.id, ResourceGeneration: 1, Capability: capability, Direction: direction, Port: peernetwork.NetworkPort, ExpiresAt: g.expiry.Unix()})
			scopes++
		}
	}
	// Durable personal-machine connectivity is distinct from application access.
	// Exact access-session scopes above still authorize every application stream.
	meshEntries, err := s.mesh.at(ctx, tx, self.AccountID, basis.mesh.seq)
	if err != nil {
		return nil, err
	}
	mesh, err := personalNetworkPeers(ctx, tx, self, now, &expiry, admittedPeers, live["machine_network"], meshEntries, basis)
	if err != nil {
		return nil, err
	}
	scoped := false
	if self.Role == peernetwork.RoleCLI {
		scoped, mesh, err = scopedTokenPeers(ctx, tx, self.EndpointID, mesh)
	} else {
		mesh, err = withoutUnknownTokens(ctx, tx, self.EndpointID, mesh)
	}
	if err != nil {
		return nil, err
	}
	for _, binding := range mesh {
		p := byPeer[binding.EndpointID]
		if p == nil {
			if len(byPeer) >= maximumAccountEndpoints {
				return nil, ErrResourceLimit
			}
			p = &networkPeer{Identity: binding}
			byPeer[binding.EndpointID] = p
		}
		if scopes >= peernetwork.MaxScopes {
			return nil, ErrResourceLimit
		}
		meshExpiry := expiry.Unix()
		if untilRevoked {
			meshExpiry = 0
		}
		p.Scopes = append(p.Scopes, personalNetworkScope(self, binding, meshExpiry))
		scopes++
	}
	var memberSSOEnd sql.NullTime
	var relayTeams []string
	if untilRevoked && self.Role == peernetwork.RoleMachine {
		offline, err := offlineAccessPeers(ctx, tx, self, now, meshEntries, basis.mesh.validUntil)
		if err != nil {
			return nil, err
		}
	offlinePeers:
		for _, o := range offline {
			memberSSOEnd = o.ssoEnd // the same in every row
			p := byPeer[o.binding.EndpointID]
			if p == nil {
				if len(byPeer) >= maximumAccountEndpoints {
					break
				}
				p = &networkPeer{Identity: o.binding}
				byPeer[o.binding.EndpointID] = p
				if o.certExpiry.After(now) && o.certExpiry.Before(expiry) {
					expiry = o.certExpiry
				}
			}
			for _, capability := range o.capabilities {
				if scopes >= peernetwork.MaxScopes {
					break offlinePeers
				}
				p.Scopes = append(p.Scopes, networkScope{ResourceKind: "machine_access", ResourceID: self.EndpointID, ResourceGeneration: uint64(o.generation), Capability: capability, Direction: "accept", Port: peernetwork.NetworkPort, ExpiresAt: 0})
				scopes++
			}
		}
	}
	signals := []accountSignal{{[]string{self.AccountID}, basis.mesh.signal}}
	var others []string // the peers' accounts, read from the snapshot their rows came from
	for _, p := range byPeer {
		if account := p.Identity.AccountID; account != self.AccountID && !slices.Contains(others, account) {
			others = append(others, account)
		}
	}
	if len(others) > 0 {
		signal, err := meshSignal(ctx, tx, others...)
		if err != nil {
			return nil, err
		}
		signals = append(signals, accountSignal{others, signal})
	}
	teams, err := teamKeys(ctx, tx, policyKeys(self, byPeer))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil { // no snapshot is held while another endpoint's build of the hosts is awaited
		return nil, err
	}
	// A host names no token session (offlineAccessPeers), so its scopes would be answered by none; the session of a
	// token with a scope, or of a team's, does not learn of the hosts at all. An open session may pair either with one all the same: the grant depends
	// on the teams of every host among the peers.
	if named := untilRevoked && !scoped; self.Role == peernetwork.RoleCLI && (named || len(grants) > 0) {
		hosts, err := s.teamHosts(ctx, conn, self.AccountID, basis.entitlement, now)
		if err != nil {
			return nil, err
		}
		if named {
			signals = append(signals, hosts.signals...)
			for _, key := range hosts.keys {
				if strings.HasPrefix(key, "team:") {
					teams = append(teams, key)
				}
			}
		}
	teamHosts:
		for _, h := range hosts.hosts {
			p := byPeer[h.binding.EndpointID]
			if p != nil {
				relayTeams, p.teams = append(relayTeams, h.teams...), h.teams
			}
			if !named {
				continue
			}
			if p == nil {
				if len(byPeer) >= maximumAccountEndpoints {
					break
				}
				relayTeams = append(relayTeams, h.teams...)
				p = &networkPeer{Identity: h.binding, teams: h.teams}
				byPeer[h.binding.EndpointID] = p
				if h.certExpiry.After(now) && h.certExpiry.Before(expiry) {
					expiry = h.certExpiry
				}
			}
			for _, capability := range h.capabilities {
				if scopes >= peernetwork.MaxScopes {
					break teamHosts
				}
				p.Scopes = append(p.Scopes, networkScope{ResourceKind: "machine_access", ResourceID: h.binding.EndpointID, ResourceGeneration: uint64(h.generation), Capability: capability, Direction: "dial", Port: peernetwork.NetworkPort, ExpiresAt: 0})
				scopes++
			}
		}
	}
	slices.Sort(relayTeams)
	relayTeams = slices.Compact(relayTeams)
	peerIDs := make([]string, 0, len(byPeer))
	for id := range byPeer {
		peerIDs = append(peerIDs, id)
	}
	sort.Strings(peerIDs)
	machineTeams, err := teamsOfMachines(ctx, conn, append([]string{self.EndpointID}, peerIDs...))
	if err != nil {
		return nil, err
	}
	var loginTeams map[string][]string
	if self.Role == peernetwork.RoleMachine && machineTeams[self.EndpointID] == "" && len(others) > 0 {
		if loginTeams, err = sharedWith(ctx, conn, self.EndpointID, others); err != nil {
			return nil, err
		}
	}
	peers := make([]networkPeer, 0, len(peerIDs))
	for _, id := range peerIDs {
		p := byPeer[id]
		sort.Slice(p.Scopes, func(i, j int) bool {
			if p.Scopes[i].ResourceID != p.Scopes[j].ResourceID {
				return p.Scopes[i].ResourceID < p.Scopes[j].ResourceID
			}
			return p.Scopes[i].Capability < p.Scopes[j].Capability
		})
		switch team := machineTeams[id]; {
		case team != "":
			p.teams = []string{team}
		case self.Role == peernetwork.RoleMachine:
			p.teams = loginTeams[p.Identity.AccountID]
		default:
			p.shared = len(p.teams) > 0
		}
		peers = append(peers, *p)
	}
	// The document holds until its earliest time-based input: the refresh hint (certificates) and every grant expiry.
	// The account-wide entries it was built from are up to meshMaxAge old: its rows are never older than maxPolicyAge.
	validUntil := now.Add(maxPolicyAge - meshMaxAge)
	if expiry.Before(validUntil) {
		validUntil = expiry
	}
	for _, g := range grants {
		if g.expiry.After(now) && g.expiry.Before(validUntil) {
			validUntil = g.expiry
		}
	}
	if end := basis.entitlement; !end.IsZero() && end.Before(validUntil) {
		validUntil = end
	}
	if memberSSOEnd.Valid && memberSSOEnd.Time.Before(validUntil) {
		validUntil = memberSSOEnd.Time
	}
	keys := append(policyKeys(self, byPeer), teams...)
	slices.Sort(keys)
	return &policyDoc{self: self, team: machineTeams[self.EndpointID], peers: peers, expiry: expiry, validUntil: validUntil, keys: slices.Compact(keys), signals: signals, relayTeams: relayTeams}, nil
}

// signConfiguration signs one request's answer from a policy document: the configuration under this request's
// generation, the regional candidates and relay grants from the current relay nodes.
func (s *NetworkService) signConfiguration(ctx context.Context, in NetworkConfigRequest, doc *policyDoc, generation int64, now time.Time) (NetworkConfigResult, error) {
	nodes, err := s.endpointRelays(ctx, s.store.SQL(), doc, now)
	if err != nil {
		return NetworkConfigResult{}, err
	}
	nodes, peers := meetOnTeamRelays(nodes, doc)
	claims := configurationClaims(s.issuer, now, doc.expiry, generation, doc.self, peers, in.CapVersion)
	token, err := s.signer.SignNetworkConfiguration(claims)
	if err != nil {
		return NetworkConfigResult{}, err
	}
	if len(token) > networkConfigLimit {
		return NetworkConfigResult{}, ErrResourceLimit
	}
	candidates, err := s.regionalCandidates(nodes, in.UserID, in.EndpointID, generation, now)
	if err != nil {
		return NetworkConfigResult{}, err
	}
	if len(candidates) > networkConfigLimit {
		slog.Warn("peer network authority unavailable", "site", "network.go:500")
		return NetworkConfigResult{}, ErrUnavailable
	}
	relayGrants, err := s.relayGrants(nodes, doc.self, doc.peers, generation, now)
	if err != nil {
		return NetworkConfigResult{}, err
	}
	result := NetworkConfigResult{Configuration: token, CandidateSet: candidates, RelayGrants: relayGrants}
	digest := answerDigest(claims, nodes, in.HomeRelay)
	if result.ConfigurationDelta = s.sent.answer(in.EndpointID, in.BaseGeneration, token, claims, digest, earliestObservation(nodes), now); result.ConfigurationDelta != nil {
		result.Configuration = ""
	}
	return result, nil
}

// earliestObservation is the oldest health or capacity observation among nodes, zero when there are none.
func earliestObservation(nodes []relayNodeRow) time.Time {
	var earliest time.Time
	for _, n := range nodes {
		for _, at := range []time.Time{n.observed, n.capacityAt} {
			if earliest.IsZero() || at.Before(earliest) {
				earliest = at
			}
		}
	}
	return earliest
}

func personalNetworkScopeID(self, peer networkBinding) string {
	first, second := self.EndpointID, peer.EndpointID
	if second < first {
		first, second = second, first
	}
	hash := sha256.Sum256([]byte(self.AccountID + "\x00" + first + "\x00" + second))
	return "network_" + hex.EncodeToString(hash[:])
}

// personalNetworkScope is a mesh scope ending at expiresAt (a Unix time; 0 means until revoked).
func personalNetworkScope(self, peer networkBinding, expiresAt int64) networkScope {
	direction := "dial"
	if self.Role == peernetwork.RoleMachine && (peer.Role == peernetwork.RoleCLI || self.EndpointID > peer.EndpointID) {
		direction = "accept"
	}
	return networkScope{ResourceKind: "machine_network", ResourceID: personalNetworkScopeID(self, peer), ResourceGeneration: 1, Capability: "connect", Direction: direction, Port: peernetwork.NetworkPort, ExpiresAt: expiresAt}
}

func personalNetworkPeers(ctx context.Context, tx *sql.Tx, self networkBinding, now time.Time, expiry *time.Time, admittedPeers map[string]bool, admittedNetworks []string, mesh map[string]networkBinding, basis *accountBasis) ([]networkBinding, error) {
	if self.Role == peernetwork.RoleMachine {
		var personal bool
		if err := tx.QueryRowContext(ctx, `SELECT owner_team_id IS NULL FROM paperboat.user_machines WHERE id=$1 AND user_id=$2`, self.EndpointID, self.AccountID).Scan(&personal); err != nil {
			return nil, err
		}
		if !personal {
			return nil, nil
		}
	}
	var ids []string
	for _, m := range basis.members {
		if m.endpoint != self.EndpointID && (m.role == peernetwork.RoleMachine || self.Role == peernetwork.RoleMachine) {
			ids = append(ids, m.endpoint)
		}
	}
	// Every endpoint of the account is a peer; the bound is the stated product
	// maximum, and the signed configuration size is checked where it is built.
	if len(ids) > maximumAccountEndpoints {
		return nil, ErrResourceLimit
	}
	// The shared mesh (mesh.go) holds every peer with a current certificate, built once per change: a peer is read
	// from it, not loaded again per endpoint (3 queries per peer). A peer this endpoint reports as admitted may keep
	// a superseded or expired certificate, so it alone is loaded as before.
	if end := basis.mesh.validUntil; end.After(now) && end.Before(*expiry) {
		*expiry = end // the earliest certificate of the mesh: never later than this endpoint's peers' own
	}
	peers := make([]networkBinding, 0, len(ids))
	for _, id := range ids {
		if admittedPeers[id] || slices.Contains(admittedNetworks, personalNetworkScopeID(self, networkBinding{Binding: peernetwork.Binding{EndpointID: id}})) {
			binding, certExpiry, err := loadNetworkBinding(ctx, tx, self.AccountID, id, now, true)
			if err == sql.ErrNoRows || err == ErrUnavailable {
				continue
			}
			if err != nil {
				return nil, err
			}
			if certExpiry.After(now) && certExpiry.Before(*expiry) {
				*expiry = certExpiry
			}
			peers = append(peers, binding)
			continue
		}
		if binding, ok := mesh[id]; ok {
			peers = append(peers, binding)
		}
	}
	return peers, nil
}

// scopeKnowsMachine is whether the scope of token t covers something on machine m of the token's workspace, or its
// session c signed in on it: only then do the two see each other.
const scopeKnowsMachine = `(m.id=c.user_machine_id
  OR (t.team_id IS NULL OR EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b WHERE b.team_id=t.team_id AND b.resource_kind='machine' AND b.resource_id=m.id AND b.active))
   AND paperboat.api_token_scope_sees(t.id,m.id,NULL))`

// tokenIsNarrower is whether token t reaches less than its person: it has a scope, or it is a team's.
const tokenIsNarrower = `(t.scope IS NOT NULL OR t.team_id IS NOT NULL)`

// scopedTokenPeers is mesh as the session of an API token with a scope, or of a team's, may know it: only the machines
// scopeKnowsMachine. Any other session (scoped false) knows all of them. Peers of an open access session are not in question: each was opened
// under the scope.
func scopedTokenPeers(ctx context.Context, tx *sql.Tx, session string, mesh []networkBinding) (scoped bool, _ []networkBinding, _ error) {
	ids := make([]string, len(mesh))
	for i, binding := range mesh {
		ids[i] = binding.MachineID
	}
	covered, err := stringSet(ctx, tx, `SELECT coalesce(m.id,'') FROM paperboat.cli_client_sessions c
 JOIN paperboat.api_tokens t ON t.id=c.api_token_id AND `+tokenIsNarrower+`
 LEFT JOIN paperboat.user_machines m ON m.id=ANY($2::text[]) AND `+scopeKnowsMachine+`
 WHERE c.id=$1`, session, ids)
	if err != nil || len(covered) == 0 {
		return false, mesh, err
	}
	return true, slices.DeleteFunc(mesh, func(b networkBinding) bool { return !covered[b.MachineID] }), nil
}

// withoutUnknownTokens is mesh as machine may know it: without the sessions of API tokens that do not know the
// machine. Their documents leave it out, so nothing could connect; it need not learn that they exist.
func withoutUnknownTokens(ctx context.Context, tx *sql.Tx, machine string, mesh []networkBinding) ([]networkBinding, error) {
	var sessions []string
	for _, binding := range mesh {
		if binding.Role == peernetwork.RoleCLI {
			sessions = append(sessions, binding.EndpointID)
		}
	}
	if len(sessions) == 0 {
		return mesh, nil
	}
	unknown, err := stringSet(ctx, tx, `SELECT c.id FROM paperboat.cli_client_sessions c
 JOIN paperboat.api_tokens t ON t.id=c.api_token_id AND `+tokenIsNarrower+`
 JOIN paperboat.user_machines m ON m.id=$1
 WHERE c.id=ANY($2::text[]) AND `+scopeKnowsMachine+` IS NOT TRUE`, machine, sessions)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(mesh, func(b networkBinding) bool { return unknown[b.EndpointID] }), nil
}

func stringSet(ctx context.Context, tx *sql.Tx, query string, args ...any) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out[value] = true
	}
	return out, rows.Err()
}

// teamsOfMachines is the team of each machine of ids that is a team's.
func teamsOfMachines(ctx context.Context, conn dbConn, ids []string) (map[string]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT id,owner_team_id FROM paperboat.user_machines WHERE id=ANY($1::text[]) AND owner_team_id IS NOT NULL`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	teams := map[string]string{}
	for rows.Next() {
		var id, team string
		if err := rows.Scan(&id, &team); err != nil {
			return nil, err
		}
		teams[id] = team
	}
	return teams, rows.Err()
}

// sharedWith is, for each of accounts, the teams through which its logins reach the personal machine.
func sharedWith(ctx context.Context, conn dbConn, machine string, accounts []string) (map[string][]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT member.account_id,b.team_id FROM paperboat.team_resource_bindings b
 JOIN paperboat.team_members member ON member.team_id=b.team_id AND member.active AND member.account_id=ANY($2::text[])
 WHERE b.resource_kind='machine' AND b.resource_id=$1 AND b.active AND paperboat.team_machine_bound_for(member.account_id,b.team_id,$1)
 ORDER BY b.team_id`, machine, accounts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	teams := map[string][]string{}
	for rows.Next() {
		var account, team string
		if err := rows.Scan(&account, &team); err != nil {
			return nil, err
		}
		teams[account] = append(teams[account], team)
	}
	return teams, rows.Err()
}

// relayGrants signs one grant per eligible relay node, each for every peer the relay may connect the endpoint with: the relay carries a
// pair only when both hold a scope for it. A connection of a team goes only over the team's relays and any other only over those of the
// endpoint's own workspace, so neither ever carries the other's.
// Relay traffic is never refused for bandwidth (a relay caps each account's speed instead, relay/derpquic).
func (s *NetworkService) relayGrants(nodes []relayNodeRow, self networkBinding, peers []networkPeer, generation int64, now time.Time) ([]string, error) {
	grants := make([]string, 0, 4)
	relays := 0
	for _, n := range nodes {
		if !n.relay {
			continue
		}
		if relays == peernetwork.MaxRegionalCandidates {
			break // the first ones of every list, as in regionalCandidates
		}
		relays++
		nodeID, processEpoch, nodeGeneration := n.id, n.processEpoch, n.nodeGeneration
		// Not capped by the configuration's refresh hint or the relay's registry lease: a grant is bound to this
		// configuration's generation and to the relay's process epoch, and is withdrawn by a relay fence, not by
		// running out (relaylimits.MaxGrantLifetime).
		expires := now.Add(relaylimits.MaxGrantLifetime)
		claims := peernetwork.RelayGrant{Version: peernetwork.RelayGrantVersion, Issuer: s.issuer, Audience: peernetwork.RelayGrantAudience, IssuedAt: now.Unix(), ExpiresAt: expires.Unix(),
			Generation: uint64(generation), AccountID: self.AccountID, EndpointID: self.EndpointID, WireGuardPublicKey: self.WireGuardPublicKey, DiscoPublicKey: self.DiscoPublicKey,
			CertificateFingerprint: self.QUICCertificateFingerprint, QUICPublicKey: self.QUICPublicKey, NodeID: nodeID, NodeGeneration: uint64(nodeGeneration), ProcessEpoch: processEpoch}
		carried := slices.DeleteFunc(slices.Clone(peers), func(p networkPeer) bool {
			if len(p.teams) == 0 {
				return n.onlyTeams
			}
			return !n.carries(p.teams)
		})
		parts := relayGrantMembershipParts(relayGrantMemberships(self, carried, expires.Unix()))
		if len(parts) > peernetwork.MaxGrantParts { // the relay refuses a longer credential
			slog.Warn("peer network authority unavailable", "site", "network.go:relayGrantParts")
			return nil, ErrUnavailable
		}
		for _, part := range parts {
			g := claims
			g.Memberships = part
			grant, err := s.signer.SignRelayGrant(g)
			if err != nil {
				return nil, err
			}
			if len(grant) > peernetwork.MaxGrantBytes { // the relay refuses a longer token
				slog.Warn("peer network authority unavailable", "site", "network.go:653")
				return nil, ErrUnavailable
			}
			grants = append(grants, grant)
		}
	}
	return grants, nil
}

// relayGrantMembershipParts splits memberships into grant parts within the relay's token bound (the token is the base64
// of the claims; identity claims and header take well under 4 KiB). There is always one part, empty for an endpoint
// without relayable peers.
func relayGrantMembershipParts(memberships []networkScope) [][]networkScope {
	budget := peernetwork.MaxGrantBytes*3/4 - 4<<10
	parts := [][]networkScope{{}}
	used := 0
	for _, m := range memberships {
		raw, _ := json.Marshal(m)
		last := len(parts) - 1
		if used+len(raw)+1 > budget {
			parts, last, used = append(parts, nil), last+1, 0
		}
		parts[last] = append(parts[last], m)
		used += len(raw) + 1
	}
	return parts
}

// relayGrantMemberships is what one relay grant carries for peers: memberships, not a list of peers (PLAN 3b "Relay
// pair authorization by membership"; Tailscale's DERP server authorizes a node once and keeps no per-peer lists,
// derp/derpserver/derpserver.go verifyClient). The account mesh, a per-pair machine_network scope per peer in the
// configuration, becomes the account's one network (peernetwork.AccountNetworkID) in each direction this endpoint
// holds; the relay pairs two endpoints of one account holding it in opposite directions (derpquic membership.go). A
// peer without a mesh scope (a team or another account's endpoint) adds its relay scopes (relayGrantScopes), each once.
// A grant is then O(memberships), not O(peers): a mesh endpoint of any account size carries one or two.
// None is left out: relayGrantMembershipParts splits them into as many parts as the relay's token bound needs.
func relayGrantMemberships(self networkBinding, peers []networkPeer, grantExpiry int64) []networkScope {
	relayable := make([][]networkScope, 0, len(peers))
	for _, peer := range peers {
		if peer.Identity.WireGuardPublicKey != "" { // one without a key cannot be relayed
			relayable = append(relayable, peer.Scopes)
		}
	}
	return peernetwork.RelayGrantMemberships(self.AccountID, relayable, grantExpiry)
}

func (s *NetworkService) regionalCandidates(rows []relayNodeRow, accountID, endpointID string, generation int64, now time.Time) (string, error) {
	nodes := make([]peernetwork.RegionalNode, 0, peernetwork.MaxRegionalCandidates)
	for i, r := range rows {
		if i == peernetwork.MaxRegionalCandidates {
			break
		}
		n := peernetwork.RegionalNode{NodeID: r.id, NodeGeneration: uint64(r.nodeGeneration), ProcessEpoch: r.processEpoch, Region: r.region, FailureDomain: r.failureDomain, EndpointHost: r.host, EndpointIPv4: r.ingressIPv4.String, EndpointIPv6: r.ingressIPv6.String, State: r.state, Partial: r.onlyTeams, Keep: r.keep}
		roles, transports, pin, tcpPort, quicPort := r.roles, r.transports, r.pin, r.tcpPort, r.quicPort
		observed, expires, capacityAt, drain, selfHosted := r.observed, r.expires, r.capacityAt, r.drain, r.selfHosted
		// A node whose row clients would refuse is left out; it never withholds the other relays.
		if json.Unmarshal(roles, &n.Roles) != nil || json.Unmarshal(transports, &n.Transports) != nil || tcpPort < 0 || tcpPort > 65535 || quicPort < 0 || quicPort > 65535 || len(pin) != 0 && len(pin) != sha256.Size {
			//paperboat:allow-source-policy sensitive-log owner=peersessions reason=node-id-only-no-secret
			slog.Warn("regional candidates omit a relay with an invalid registry row", "site", "network.go:regionalCandidates", "node", n.NodeID)
			continue
		}
		n.EndpointTCPPort, n.EndpointQUICPort = uint16(tcpPort), uint16(quicPort)
		n.ObservedAt, n.ExpiresAt, n.CapacityObservedAt = observed.Unix(), expires.Unix(), capacityAt.Unix()
		if drain.Valid {
			deadline := drain.Time.Unix()
			n.DrainDeadline = &deadline
		}
		if len(pin) != 0 {
			n.TLSSPKISHA256 = base64.RawURLEncoding.EncodeToString(pin)
		}
		if selfHosted || s.ownRelays {
			n.Hosting = peernetwork.HostingSelfHosted
		}
		if r.tunnelHost != "" && n.TLSSPKISHA256 != "" { // the tunnel carries only the pinned TLS, never system-root trust
			tunnel, err := carriertunnel.URL(r.tunnelHost, carriertunnel.TargetRelay)
			n.TunnelURL = tunnel
			if err != nil { // the relay stays usable without its tunnel
				n.TunnelURL = ""
				//paperboat:allow-source-policy sensitive-log owner=peersessions reason=node-id-only-no-secret
				slog.Warn("regional candidates omit an invalid relay tunnel name", "site", "network.go:regionalCandidates", "node", n.NodeID)
			}
		}
		nodes = append(nodes, n)
	}
	expires := now.Add(relaylimits.MaxGrantLifetime) // as long as the grants of the relays it names
	return s.signer.SignRegionalCandidates(regionalCandidateSet(s.issuer, accountID, endpointID, generation, now, expires, nodes))
}

// regionalCandidateSet is the signed regional candidate set for one endpoint.
func regionalCandidateSet(issuer, accountID, endpointID string, generation int64, now, expires time.Time, nodes []peernetwork.RegionalNode) peernetwork.RegionalCandidates {
	return peernetwork.RegionalCandidates{Schema: peernetwork.RegionalCandidatesSchema, Issuer: issuer, Audience: peernetwork.RegionalCandidatesAudience, AccountID: accountID, EndpointID: endpointID,
		AuthorizationGeneration: uint64(generation), Generation: uint64(generation), IssuedAt: now.Unix(), ExpiresAt: expires.Unix(), Nodes: nodes}
}

// maximumNetworkGrants bounds the access sessions one endpoint's document carries. A terminal's session projects three
// scopes (terminal, file_transfer, private_access), so 96 access scopes held only 32 terminals per client (F21-164): the
// bound is sized for 256 sessions of three scopes, and a machine holds 100 terminals for each of two busy clients.
const maximumNetworkGrants = 256

// Application access scopes (newest first) leave room for the durable machine mesh, so
// accumulated sessions can never push it out of the configuration.
const (
	maximumNetworkScopes       = 3*maximumNetworkGrants + 32
	maximumNetworkAccessScopes = maximumNetworkScopes - 32
	maximumNetworkAccessPeers  = 48
)

// boolRank orders true before false.
func boolRank(first bool) int {
	if first {
		return 0
	}
	return 1
}

func boundGrants[T any](grants []T) []T {
	if len(grants) <= maximumNetworkGrants {
		return grants
	}
	//paperboat:allow-source-policy sensitive-log owner=peersessions reason=counts-only-no-secret-values
	slog.Warn("peer network configuration dropped the oldest access sessions", "kept", maximumNetworkGrants, "candidates", len(grants))
	return grants[:maximumNetworkGrants]
}

func validWireGuardPublicKey(key []byte) bool {
	if len(key) != curve25519.PointSize {
		return false
	}
	// X25519 rejects the low-order inputs that would produce an all-zero
	// shared secret. The scalar is validation-only and carries no identity.
	var scalar [curve25519.ScalarSize]byte
	for i := range scalar {
		scalar[i] = byte(i + 1)
	}
	_, err := curve25519.X25519(scalar[:], key)
	return err == nil
}

// admittedSeenEvery bounds the writes markAdmittedSessions makes: one per expired admitted session per interval.
const admittedSeenEvery = 10 * time.Minute

// markAdmittedSessions records that this endpoint still names its expired access sessions as admitted (an open stream
// outlives the credential), so the usermachines sweeper keeps them; one that nobody names is retired once a whole
// document lifetime has passed without it. Only the endpoint's own sessions, and only expired ones, are written.
func markAdmittedSessions(ctx context.Context, conn dbConn, in NetworkConfigRequest, ids []string, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := conn.ExecContext(ctx, `UPDATE paperboat.user_machine_access_sessions SET admitted_seen_at=$1
 WHERE id=ANY($2::text[]) AND state='active' AND expires_at<$1 AND (admitted_seen_at IS NULL OR admitted_seen_at<$1::timestamptz-make_interval(secs=>$5))
 AND ((cli_client_session_id=$3 AND user_id=$4) OR user_machine_id=$3)`, now, ids, in.EndpointID, in.UserID, admittedSeenEvery.Seconds())
	return err
}
