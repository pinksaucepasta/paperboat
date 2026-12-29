package peersessions

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The peer policy cache (PLAN 3b / WHITEBOARD "in-memory peer policy, computed on change"). Each endpoint's policy
// part of its configuration (its own binding, every peer with its scopes, the refresh hint and the peers' owning
// teams) is built once from PostgreSQL and then served from memory until something it depends on changes.
//
// One invalidation owner: the machine_events notifications named "policy:<key>". The topic publishers
// (paperboat.publish_machine_topic / publish_account_topic, migrations 110, 150 and later) send one with the machine
// id or "account:<id>" for every topic but private_routes, tunnels and machine_services (migration 453: a busy
// account's route and temporary tunnel churn dropped all of its documents about once a second); migration 334 adds
// paperboat.publish_peer_policy, which sends "policy:<key>" from a trigger on every table the
// document reads (TestPeerPolicyInvalidationCoversEveryMutationPathOnPostgres checks each write). A cached document
// depends on its own endpoint and account, on every peer's endpoint, machine and account, and on every team one of
// these accounts or machines belongs to ("team:<id>", teamKeys); a notification naming any of them drops it.
// Every server replica runs its own LISTEN session, so replicas stay in sync without talking
// to each other. A document also ends at the earliest time-based input it was built from (a grant or certificate
// expiry, a team's paid period) and after maxPolicyAge at most. Configuration requests still allocate their
// generation (one row update) and sign per request; relay rows are reused for relayNodeTTL (relay_nodes.go).
//
// Prior art: headscale compiles the policy once per change and keeps per-node filter rules in memory
// (hscontrol/policy/v2/policy.go, filterRulesMap/updateLocked); NetBird builds the account's network map in memory
// and pushes it (management/server/types/account_components.go). Both invalidate on the write path; here the write
// path is the database triggers, so writes from any replica, worker or migration are covered alike.

// maxPolicyAge bounds a cached document whose inputs did not change: defence in depth behind the notifications, not
// the mechanism. An idle daemon renews about once a minute, so this is roughly ten builds saved per endpoint.
const maxPolicyAge = 10 * time.Minute

// recentNotices is how many notifications the cache remembers to refuse a document built across one of them.
const recentNotices = 4096

// maxCachedPolicies bounds memory: a document is a few kB, so 200k endpoints is well under a GB.
const maxCachedPolicies = 200_000

type policyDoc struct {
	liveKey    string
	self       networkBinding
	team       string // of a machine that is a team's
	peers      []networkPeer
	expiry     time.Time // the configuration's refresh hint (exp), as built
	validUntil time.Time
	keys       []string // sorted (policyKeys): put binary-searches it
	signals    []accountSignal
	relayTeams []string // the teams a login's peers depend on
	// An account-wide entry (account_basis.go) has validUntil, keys and one of these.
	basis *accountBasis
	hosts []offlinePeer
}

// accountSignal is the change signal (meshSignal) of accounts a document was built from. A reader compares it with the
// database (current): this replica's LISTEN session may lag behind, or have silently lost, the notification whose
// daemon wake-up another replica delivered, and the daemon that asks once for a revocation must not get the old document.
type accountSignal struct {
	accounts []string
	signal   int64
}

// current reports whether the accounts d was built from have not changed since.
func (s *NetworkService) current(ctx context.Context, conn dbConn, d *policyDoc) bool {
	for _, built := range d.signals {
		if signal, err := meshSignal(ctx, conn, built.accounts...); err != nil || signal != built.signal {
			return false
		}
	}
	return true
}

type policyNotice struct {
	seq uint64
	key string
}

type policyCache struct {
	mu        sync.Mutex
	listening bool
	seq       uint64
	recent    []policyNotice // ring of the last recentNotices notifications, notification seq at seq%recentNotices
	docs      map[string]*policyDoc
	byKey     map[string]map[string]struct{}
	// hits and builds count served and built documents (tests and the capacity report read them).
	hits, builds uint64
	// observe, when set (tests), sees every notification key after it was applied.
	observe func(key string)
}

func newPolicyCache() *policyCache {
	return &policyCache{recent: make([]policyNotice, recentNotices), docs: map[string]*policyDoc{}, byKey: map[string]map[string]struct{}{}}
}

// begin returns the notification sequence a build starts at, and whether a document built now may be stored
// (only while a LISTEN session is attached: otherwise a change could go unseen).
func (c *policyCache) begin() (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seq, c.listening
}

func (c *policyCache) get(endpoint, liveKey string, now time.Time) *policyDoc {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := c.docs[endpoint]
	if d == nil || !c.listening || d.liveKey != liveKey || !now.Before(d.validUntil) {
		c.builds++
		return nil
	}
	c.hits++
	return d
}

// shared is the stored account-wide entry of key, if it still holds.
func (c *policyCache) shared(key string, now time.Time) *policyDoc {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d := c.docs[key]; d != nil && c.listening && now.Before(d.validUntil) {
		return d
	}
	return nil
}

// put stores a document built from a snapshot taken after start, unless a notification for one of its keys
// arrived since then (the build may have read the state before that change), or the listener lost its session.
func (c *policyCache) put(endpoint string, d *policyDoc, start uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.listening || c.noticedLocked(start, d.keys) {
		return
	}
	c.dropLocked(endpoint)
	if len(c.docs) >= maxCachedPolicies {
		for id := range c.docs { // map order: an arbitrary victim
			c.dropLocked(id)
			break
		}
	}
	c.docs[endpoint] = d
	for _, k := range d.keys {
		if c.byKey[k] == nil {
			c.byKey[k] = map[string]struct{}{}
		}
		c.byKey[k][endpoint] = struct{}{}
	}
}

// noticedLocked reports whether a notification for one of keys (sorted) may have arrived after start.
func (c *policyCache) noticedLocked(start uint64, keys []string) bool {
	if c.seq-start >= recentNotices {
		return true
	}
	for seq := start + 1; seq <= c.seq; seq++ {
		if n := c.recent[seq%recentNotices]; n.seq == seq {
			if _, found := slices.BinarySearch(keys, n.key); found {
				return true
			}
		}
	}
	return false
}

// noticed is noticedLocked for one key; without a listener nothing is known, and the caller's own bound holds.
func (c *policyCache) noticed(start uint64, key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listening && c.noticedLocked(start, []string{key})
}

func (c *policyCache) dropLocked(endpoint string) {
	d := c.docs[endpoint]
	if d == nil {
		return
	}
	delete(c.docs, endpoint)
	for _, k := range d.keys {
		delete(c.byKey[k], endpoint)
		if len(c.byKey[k]) == 0 {
			delete(c.byKey, k)
		}
	}
}

// notify drops every document that depends on key (an endpoint or machine id, "self:<id>", "account:<id>" or "team:<id>").
func (c *policyCache) notify(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	c.recent[c.seq%recentNotices] = policyNotice{seq: c.seq, key: key}
	for endpoint := range c.byKey[key] {
		c.dropLocked(endpoint)
	}
	if c.observe != nil {
		c.observe(key)
	}
}

// reset drops everything: the listener (re)attached or lost its session, so notifications may have been missed.
func (c *policyCache) reset(listening bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listening = listening
	c.seq += recentNotices + 1 // builds in flight across the reset are not stored
	c.docs = map[string]*policyDoc{}
	c.byKey = map[string]map[string]struct{}{}
}

// policyKeys are the notification keys a document depends on, besides its teams (teamKeys): its own endpoint and
// account and every peer's endpoint, machine and account. "self:" keys are its own endpoint's only:
// an access session is read by the documents of its two endpoints and no peer's (migration 513).
func policyKeys(self networkBinding, peers map[string]*networkPeer) []string {
	keys := []string{self.EndpointID, "self:" + self.EndpointID, "account:" + self.AccountID}
	if self.MachineID != "" {
		keys = append(keys, self.MachineID, "self:"+self.MachineID)
	}
	for _, p := range peers {
		keys = append(keys, p.Identity.EndpointID, "account:"+p.Identity.AccountID)
		if p.Identity.MachineID != "" {
			keys = append(keys, p.Identity.MachineID)
		}
	}
	return keys
}

// teamKeys are the keys of the teams the accounts and machines among keys belong to, read from the snapshot tx the
// document is built from: a team's change is notified once, as "team:<id>" (migration 817). A write that adds one of
// these relations after the snapshot also names its account or machine, so the document falls with that.
func teamKeys(ctx context.Context, tx *sql.Tx, keys []string) ([]string, error) {
	var accounts, machines []string
	for _, key := range keys {
		if account, ok := strings.CutPrefix(key, "account:"); ok {
			accounts = append(accounts, account)
		} else if !strings.HasPrefix(key, "self:") {
			machines = append(machines, key)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT 'team:'||team_id FROM (
 SELECT team_id FROM paperboat.team_members WHERE account_id=ANY($1::text[]) AND active
 UNION SELECT team_id FROM paperboat.team_resource_bindings WHERE resource_kind='machine' AND resource_id=ANY($2::text[]) AND active
 UNION SELECT b.team_id FROM paperboat.user_machines m JOIN paperboat.team_resource_bindings b ON b.resource_kind='machine' AND b.resource_id=m.id AND b.active WHERE m.user_id=ANY($1::text[])
 UNION SELECT owner_team_id FROM paperboat.user_machines WHERE id=ANY($2::text[])
 UNION SELECT owner_team_id FROM paperboat.user_machines WHERE user_id=ANY($1::text[])) t WHERE team_id IS NOT NULL`, accounts, machines)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var teams []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		teams = append(teams, key)
	}
	return teams, rows.Err()
}

// liveKey is the canonical form of the admitted scopes a request reports: they decide which expired grants a
// document keeps, so a document is reused only for the same set.
func liveKey(live map[string][]string) string {
	kinds := make([]string, 0, len(live))
	for kind := range live {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	var b strings.Builder
	for _, kind := range kinds {
		ids := slices.Clone(live[kind])
		slices.Sort(ids)
		b.WriteString(kind)
		for _, id := range slices.Compact(ids) {
			b.WriteByte(0)
			b.WriteString(id)
		}
		b.WriteByte(1)
	}
	return b.String()
}

// policyListenPool is the direct pool (db.DB.Direct): LISTEN is session state and must not run through a pooler.
type policyListenPool interface {
	Acquire(context.Context) (*pgxpool.Conn, error)
}

// ListenPolicy keeps the policy cache's LISTEN session on machine_events for up to d, then returns so the
// supervising worker sees an iteration. The connection is kept across sessions (a read timeout leaves a pgx
// connection usable and notifications queue on it meanwhile), so the cache lives across session boundaries. Any
// failure closes the connection and drops the whole cache; the next session starts empty.
func (s *NetworkService) ListenPolicy(ctx context.Context, direct policyListenPool, d time.Duration) error {
	s.policyListen.Lock()
	defer s.policyListen.Unlock()
	if s.policyConn == nil {
		pooled, err := direct.Acquire(ctx)
		if err != nil {
			return err
		}
		// Taken out of the pool: the session outlives any one request and must not hold up the pool's Close.
		conn := pooled.Hijack()
		if _, err = conn.Exec(ctx, "LISTEN machine_events"); err != nil {
			_ = conn.Close(context.Background())
			return err
		}
		s.policyConn = conn
		s.cache.reset(true) // anything published before LISTEN took effect is not in any document now
	}
	session, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for {
		n, err := s.policyConn.WaitForNotification(session)
		if err == nil {
			// Only "policy:<key>" drops documents: the peer policy triggers (migration 334) and the topic publishers send
			// it (migration 453, except for the private_routes, tunnels and machine_services topics, which name nothing
			// a document reads). A bare key is the daemons' wake-up.
			if key, ok := strings.CutPrefix(n.Payload, "policy:"); ok {
				s.cache.notify(key)
			}
			continue
		}
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) && !s.policyConn.IsClosed() {
			return nil
		}
		s.cache.reset(false)
		_ = s.policyConn.Close(context.Background())
		s.policyConn = nil
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
}
