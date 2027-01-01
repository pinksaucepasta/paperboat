// Package machineevents tells a host that something it caches has changed, without the host polling.
// A write that changes what a machine reads calls Publish inside its transaction: that bumps the
// persisted generation of the topic for each machine and wakes the requests waiting on them.
// A host waits with the generations it last saw and is answered the moment any is higher.
package machineevents

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Topics a host can wait on. A topic carries no data, only "this changed".
const (
	TopicMachineAccess = "machine_access"
	TopicPeerNetwork   = "peer_network"
	TopicTunnels       = "tunnels"
	TopicConfig        = "config"
	TopicInventory     = "inventory"
	// TopicPresence moves when a machine the account lists comes online or goes offline. It is apart from TopicInventory,
	// so that a daemon can answer it at its own pace: a big team's machines come and go all day (migration 137).
	TopicPresence = "presence"
	// TopicMachineServices moves when a machine's published service snapshot (ports) changes. It used to
	// move the inventory topic, which made every daemon of the account re-list its machines.
	TopicMachineServices = "machine_services"
	// TopicPrivateRoutes moves when the private-access routes a machine can open change (a route becoming
	// ready, stopping, moving edge or changing audience). Time-only expiry does not move it.
	TopicPrivateRoutes = "private_routes"
	// TopicTunnelRoutes moves when the route of any tunnel of the account changes, a public one's too. Only the app's
	// account wait has it: no machine opens a public tunnel through us (migrations 733 and 843).
	TopicTunnelRoutes = "tunnel_routes"
	// TopicMachineUpdates moves when the update state of a machine the account lists changes. Only WaitInventory (an open
	// console) hears it: daemons do not show it, and a fleet update would make each of them list its machines at every step.
	TopicMachineUpdates = "machine_updates"
	// TopicRecordingPolicy moves when a team machine's recording policy may have changed (shared/recording).
	TopicRecordingPolicy = "recording_policy"
	// TopicStoredFiles moves when a stored (offline) team file becomes deliverable to a machine.
	TopicStoredFiles = "stored_files"
	// TopicRecipe moves when what a recipe machine applies changed: a new revision, a rotated key, or a
	// vault the recipe reads (GET /v1/recipe-machine). It also moves when any machine changes workspace: the host then
	// forgets the ENV it held.
	TopicRecipe = "recipe"
	// TopicTeamInbox moves when a Team Inbox request arrives for the machine's account or changes state (trigger
	// 579): the daemon reads its Inbox counts again for the menu bar app.
	TopicTeamInbox = "team_inbox"
	// TopicLANRequests moves when the machine has a LAN discovery to run or a Wake-on-LAN packet to send
	// (GET /v1/runtime-lan-requests).
	TopicLANRequests = "lan_requests"
	// TopicEdges moves when the set of Paperboat's serving edges changes (edgeset.announceServing): an edge started, came
	// back or left. It is one number for everybody, and it wakes nobody: a machine reads it in the answer of its current
	// wait, at most MaxWait later, so they do not all come at once.
	TopicEdges = "edges"
	// TopicPreferences moves when a preference of the account changes (users.preferences_generation). Only the app's
	// account wait has it by name; an open console hears it with its machine list. No daemon hears it.
	TopicPreferences = "preferences"
)

var topics = []string{TopicMachineAccess, TopicPeerNetwork, TopicTunnels, TopicConfig, TopicInventory, TopicMachineServices, TopicPrivateRoutes, TopicRecordingPolicy, TopicRecipe, TopicStoredFiles, TopicTeamInbox, TopicLANRequests, TopicEdges, TopicPresence}

// ValidTopic reports whether name is a topic a host may wait on.
func ValidTopic(name string) bool { return slices.Contains(topics, name) }

const (
	// MaxWait is the longest a request is held before answering "no change". The client marks the wait LongPoll (no
	// response-header timeout) and bounds it at machineevents.requestTimeout (70 s): an idle daemon asks once per
	// MaxWait, so 25 s made 24 of an idle machine's ~60 requests per 10 minutes (PR-03; Tailscale holds its map
	// stream open without limit, control/controlclient/map.go).
	MaxWait = 55 * time.Second
	// recheckInterval re-reads the generations during an account's wait, as the backstop for a missed notification. A new or
	// failed LISTEN connection wakes all waiters (listen, ListenFor), so a gap in listening loses
	// nothing and the backstop fires at most once in a MaxWait wait: it used to run every 5 s, ~5 queries per held
	// request, N/5 queries per second for N idle daemons.
	recheckInterval = 50 * time.Second
	maxMachinesPer  = 1024
	channel         = "machine_events"
	// MaxAccountWaits is how many WaitAccount requests one account may hold at once: each subscribes to every machine the
	// account owns. The app holds one; the rest is room for its reconnect overlapping the old request's teardown.
	MaxAccountWaits = 4
	// MaxInventoryWait is the longest WaitInventory holds: below the console relay's 35 s and Cloudflare's 100 s.
	MaxInventoryWait = 25 * time.Second
	// MaxSessionInventoryWaits and MaxAccountInventoryWaits bound the WaitInventory requests held at once: one per open
	// console tab, for one browser session and for all sessions of the account.
	MaxSessionInventoryWaits = 6
	MaxAccountInventoryWaits = 24
)

var (
	ErrInvalid = errors.New("invalid machine event request")
	// ErrTooManyWaits is WaitAccount or WaitInventory refusing a request past its cap; the caller retries later.
	ErrTooManyWaits = errors.New("too many account event waits")
)

// Execer is the part of a transaction or pool Publish needs.
type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// Publish records that topic changed for the given machines and wakes anyone waiting. Unknown machine
// ids are ignored. Call it in the transaction that makes the change: a rolled-back write publishes
// nothing, and the wake-up is delivered only once the generation is committed.
func Publish(ctx context.Context, tx Execer, machineIDs []string, topic string) error {
	if !ValidTopic(topic) {
		return ErrInvalid
	}
	if len(machineIDs) == 0 {
		return nil
	}
	if len(machineIDs) > maxMachinesPer {
		return ErrInvalid
	}
	_, err := tx.Exec(ctx, `SELECT paperboat.publish_machine_topic($1::text[],$2)`, machineIDs, topic)
	return err
}

// PublishAudience moves topic for the machines themselves and for every account that sees any of them (its owner, its
// team's owner and admins, the people a rule lets reach it): paperboat.machines_audience_accounts, the set the inventory triggers
// use. An account's topic wakes its machines and its own waits, so a member with no machine of their own hears it too.
// Used for real transitions only (a goodbye, a tag), never for heartbeats: per heartbeat fan-out woke
// every daemon (PLAN machine topic fan-out, ~107 updates/s).
func PublishAudience(ctx context.Context, tx Execer, machineIDs []string, topic string) error {
	if !ValidTopic(topic) || len(machineIDs) == 0 {
		return ErrInvalid
	}
	_, err := tx.Exec(ctx, `SELECT paperboat.publish_machine_topic($1::text[], $2), paperboat.publish_machines_audience($1::text[], $2)`, machineIDs, topic)
	return err
}

// PublishPresence moves TopicPresence for every account that sees one of the machines.
func PublishPresence(ctx context.Context, tx Execer, machineIDs []string) error {
	_, err := tx.Exec(ctx, `SELECT paperboat.publish_machines_audience($1::text[], $2)`, machineIDs, TopicPresence)
	return err
}

// PublishMachineUpdate moves TopicMachineUpdates for every account that sees the machine, on the keys daemons do not hear.
func PublishMachineUpdate(ctx context.Context, tx Execer, machineID string) error {
	_, err := tx.Exec(ctx, `SELECT paperboat.publish_machines_audience(ARRAY[$1::text], $2)`, machineID, TopicMachineUpdates)
	return err
}

// PublishAccount moves topic for one account: a change to something only that account lists (its phones).
func PublishAccount(ctx context.Context, tx Execer, account, topic string) error {
	if !ValidTopic(topic) || account == "" {
		return ErrInvalid
	}
	_, err := tx.Exec(ctx, `SELECT paperboat.publish_account_topic(ARRAY[$1::text], $2)`, account, topic)
	return err
}

// Hub holds waiting requests and wakes them on notifications from PostgreSQL.
type Hub struct {
	// pool serves the queries; direct holds the LISTEN session (db.DB.Direct).
	pool   *db.Pool
	direct *pgxpool.Pool
	mu     sync.Mutex
	subs   map[string]map[chan struct{}]struct{}
	// listenConn is the LISTEN connection kept between sessions; listening holds one session at a time and guards it.
	listening  sync.Mutex
	listenConn *pgx.Conn
	// accountWaits counts the held requests per account (WaitAccount) and per inventory key (WaitInventory), under mu.
	accountWaits map[string]int
	// caches hear every notification before the waiters it wakes (under mu); known is what each waiting machine's
	// generations are, so a wait that finds nothing new reads nothing.
	caches []invalidated
	// attached is whether the LISTEN connection stands (under mu), for a cache made while it does.
	attached bool
	known    *Cache[generations]
	edges    *Cache[int64] // the generation of TopicEdges
	// draining closes when the server shuts down: every held wait answers "no change" at once, so the
	// host waits again on a server that stays up instead of having its request reset (F21-09).
	draining  chan struct{}
	drainOnce sync.Once
}

func NewHub(pool *db.Pool, direct *pgxpool.Pool) *Hub {
	h := &Hub{pool: pool, direct: direct, subs: map[string]map[chan struct{}]struct{}{}, accountWaits: map[string]int{}, draining: make(chan struct{})}
	h.known = NewCache[generations](h, knownMaxAge)
	h.edges = NewCache[int64](h, knownMaxAge)
	return h
}

// knownMaxAge is how long a machine's generations are answered from memory: defence in depth behind the notifications.
const knownMaxAge = 5 * time.Minute

type generations struct {
	account string
	teams   []string // the keys of the account's teams (teamKey), sorted
	topics  map[string]int64
}

func (h *Hub) eachCache(f func(invalidated)) {
	h.mu.Lock()
	caches := h.caches
	h.mu.Unlock()
	for _, c := range caches {
		f(c)
	}
}

func (h *Hub) resetCaches(listening bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.attached = listening
	for _, c := range h.caches {
		c.reset(listening)
	}
}

// holdAccountWait takes one of the account's MaxAccountWaits slots; release gives it back (every exit path must).
func (h *Hub) holdAccountWait(account string) (release func(), ok bool) {
	return h.hold(account, MaxAccountWaits)
}

// hold takes one of key's limit slots; release gives it back.
func (h *Hub) hold(key string, limit int) (release func(), ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.accountWaits[key] >= limit {
		return nil, false
	}
	h.accountWaits[key]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.accountWaits[key]--; h.accountWaits[key] <= 0 {
			delete(h.accountWaits, key)
		}
	}, true
}

func (h *Hub) subscribe(machineID string) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	return ch, h.subscribeTo(machineID, ch)
}

// subscribeTo registers ch on key, so one channel can wait on several keys.
func (h *Hub) subscribeTo(key string, ch chan struct{}) func() {
	h.mu.Lock()
	if h.subs[key] == nil {
		h.subs[key] = map[chan struct{}]struct{}{}
	}
	h.subs[key][ch] = struct{}{}
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.subs[key], ch)
		if len(h.subs[key]) == 0 {
			delete(h.subs, key)
		}
		h.mu.Unlock()
	}
}

// waiter is one held request and the keys it is woken by.
type waiter struct {
	hub  *Hub
	wake chan struct{}
	stop map[string]func()
}

func (h *Hub) newWaiter() *waiter {
	return &waiter{hub: h, wake: make(chan struct{}, 1), stop: map[string]func(){}}
}

// watch adds keys and reports whether one of them is new: what was read before that may miss a change to it.
func (w *waiter) watch(keys ...string) (added bool) {
	for _, key := range keys {
		if w.stop[key] == nil {
			w.stop[key], added = w.hub.subscribeTo(key, w.wake), true
		}
	}
	return added
}

func (w *waiter) close() {
	for _, stop := range w.stop {
		stop()
	}
}

func (h *Hub) wake(machineID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[machineID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (h *Hub) wakeAll() {
	h.mu.Lock()
	machines := make([]string, 0, len(h.subs))
	for id := range h.subs {
		machines = append(machines, id)
	}
	h.mu.Unlock()
	for _, id := range machines {
		h.wake(id)
	}
}

// ListenFor listens for notifications for up to d and then returns, so a supervising worker sees a
// finished iteration every d. The LISTEN connection is kept across sessions (as peersessions ListenPolicy keeps its
// own: a read timeout leaves a pgx connection usable and notifications queue on it meanwhile). Waiters are woken when a
// connection starts listening and when it fails, so nothing published while no listener was attached is missed. A failed
// session is not an error for the worker: it pauses briefly and the next session reconnects.
func (h *Hub) ListenFor(ctx context.Context, d time.Duration) error {
	h.listening.Lock()
	defer h.listening.Unlock()
	session, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	h.eachCache(func(c invalidated) { c.expire(time.Now()) })
	if _ = h.listen(session); session.Err() == nil { // it returned before the session's end: the connection failed
		h.wakeAll()
		select {
		case <-session.Done():
		case <-time.After(time.Second):
		}
	}
	if ctx.Err() != nil && h.listenConn != nil {
		h.closeListenConn()
	}
	return ctx.Err()
}

func (h *Hub) closeListenConn() {
	h.resetCaches(false)
	_ = h.listenConn.Close(context.Background())
	h.listenConn = nil
}

func (h *Hub) listen(ctx context.Context) error {
	if h.listenConn != nil {
		// A connection that died without a word would stay silent for as long as TCP keepalive allows: ask once a session.
		check, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := h.listenConn.Ping(check)
		cancel()
		if err != nil {
			h.closeListenConn()
		}
	}
	if h.listenConn == nil {
		pooled, err := h.direct.Acquire(ctx)
		if err != nil {
			return err
		}
		// Taken out of the pool: it outlives a session and must not hold up the pool's Close.
		h.listenConn = pooled.Hijack()
		if _, err := h.listenConn.Exec(ctx, "LISTEN "+channel); err != nil {
			h.closeListenConn()
			return err
		}
		h.resetCaches(true)
		h.wakeAll() // anything published before LISTEN took effect
	}
	for {
		notification, err := h.listenConn.WaitForNotification(ctx)
		if err != nil {
			if h.listenConn.IsClosed() || !errors.Is(err, context.DeadlineExceeded) {
				h.closeListenConn()
				if ctx.Err() != nil {
					h.wakeAll() // broken just as the session ended: ListenFor does not see it as a failure
				}
			}
			return err
		}
		h.eachCache(func(c invalidated) { c.drop(notification.Payload) })
		h.wake(notification.Payload)
	}
}

// Drain answers every held and later wait with "no change" right away.
func (h *Hub) Drain() { h.drainOnce.Do(func() { close(h.draining) }) }

// DrainSignal closes when Drain is called.
func (h *Hub) DrainSignal() <-chan struct{} { return h.draining }

// Draining reports whether Drain has been called.
func (h *Hub) Draining() bool {
	select {
	case <-h.draining:
		return true
	default:
		return false
	}
}

// Wait returns the topics the host waits on (the keys of known) whose generation is higher than the one it
// knows, as soon as there is one. Topics the host did not list are not reported: they would wake it for
// changes it does not consume. It returns an empty map when maxWait passes with
// no change, and ctx's error if the request is abandoned.
func (h *Hub) Wait(ctx context.Context, machineID string, known map[string]int64, maxWait time.Duration) (map[string]int64, error) {
	if machineID == "" || maxWait <= 0 || maxWait > MaxWait {
		return nil, ErrInvalid
	}
	for name, generation := range known {
		if !ValidTopic(name) || generation < 0 {
			return nil, ErrInvalid
		}
	}
	// Audience-wide topics are published per account (migration 149) or per team (817): the machine's own row plus
	// its account's and the account's teams' is its generation, and a notification for any of them wakes it.
	held, ok := h.known.Get(machineID)
	account, teams := held.account, held.teams
	if !ok {
		if err := h.pool.QueryRow(ctx, `SELECT m.user_id,ARRAY(`+teamKeys+` WHERE t.account_id=m.user_id AND t.active) FROM paperboat.user_machines m WHERE m.id=$1`, machineID).Scan(&account, &teams); err != nil {
			return nil, err
		}
		slices.Sort(teams)
	}
	w := h.newWaiter()
	defer w.close()
	w.watch(machineID, accountKey(account))
	w.watch(teams...)
	deadline := time.NewTimer(maxWait)
	defer deadline.Stop()
	for {
		held, err := h.current(ctx, machineID, account, teams)
		if err != nil {
			return nil, err
		}
		if teams = held.teams; w.watch(teams...) {
			continue // a team joined during the wait
		}
		changed, err := h.changed(ctx, held.topics, known)
		if err != nil || len(changed) > 0 {
			return changed, err
		}
		select {
		case <-w.wake:
		case <-deadline.C:
			return map[string]int64{}, nil
		case <-h.draining:
			return map[string]int64{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// accountTopics are the topics a signed-in account (the phone app) may wait on: what its screens list. A topic that
// only a host consumes (config, peer_network, recipe, recording_policy) is not offered.
var accountTopics = []string{TopicInventory, TopicMachineServices, TopicMachineAccess, TopicTunnelRoutes, TopicPrivateRoutes, TopicTunnels, TopicStoredFiles, TopicTeamInbox, TopicPresence, TopicPreferences}

// ValidAccountTopic reports whether name is a topic an account may wait on (WaitAccount).
func ValidAccountTopic(name string) bool { return slices.Contains(accountTopics, name) }

// WaitAccount is Wait for the account itself: it answers with the account topics whose generation differs from the
// one in known (the keys of known), as soon as there is one, an empty map after maxWait or while draining, and ctx's
// error if the request is abandoned. A topic's generation is the account's own row (audience-wide changes) plus the
// rows of the machines the account owns (temporary tunnels, tunnels, files, access), so one wait covers everything the account
// lists. It differs from known rather than exceeds it because deleting a machine removes its rows.
// Only the account's personal machines count (owner_team_id IS NULL, not revoked or deleted): a team machine keeps the
// enroller's user_id, so counting it would keep waking a member who has since left the team.
// shortcut: machines of a team (including ones the account enrolled) and of other owners move only the account topics:
// their temporary tunnels, tunnels, files and access (migration 470 publishes per machine) do not wake this wait, so the app also
// refreshes when it returns to the foreground; an account with more than maxMachinesPer personal machines is woken for
// the extra ones only by the recheck. Upgrade when the app must follow a team machine at once (that needs a membership
// check on the audience).
// At most MaxAccountWaits run per account: more is ErrTooManyWaits.
func (h *Hub) WaitAccount(ctx context.Context, account string, known map[string]int64, maxWait time.Duration) (map[string]int64, error) {
	if account == "" || maxWait <= 0 || maxWait > MaxWait {
		return nil, ErrInvalid
	}
	for name, generation := range known {
		if !ValidAccountTopic(name) || generation < 0 {
			return nil, ErrInvalid
		}
	}
	release, ok := h.holdAccountWait(account)
	if !ok {
		return nil, ErrTooManyWaits
	}
	defer release()
	w := h.newWaiter()
	defer w.close()
	w.watch(accountKey(account), appKey(account))
	deadline := time.NewTimer(maxWait)
	defer deadline.Stop()
	recheck := time.NewTicker(recheckInterval)
	defer recheck.Stop()
	for {
		// Subscribe before reading, so a change between the read and the wait is not lost. A machine added or a team
		// joined later moves the account's inventory, which wakes this loop to subscribe to it.
		keys, err := h.watchedKeys(ctx, account)
		if err != nil {
			return nil, err
		}
		w.watch(keys...)
		changed, err := h.changedAccount(ctx, account, known)
		if err != nil || len(changed) > 0 {
			return changed, err
		}
		select {
		case <-w.wake:
		case <-recheck.C:
		case <-deadline.C:
			return map[string]int64{}, nil
		case <-h.draining:
			return map[string]int64{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// WaitInventory returns the generation of everything account sees in its machine list (its own machines and phones, its
// teams' machines and those shared with it), as soon as it differs from known, or known after maxWait or while draining.
// The generation is the account's preferences and its inventory and update topics, which every change to a listed machine moves for each
// account that sees it (or for its team), so the account's and its teams' keys are enough however many machines there
// are, and nothing is read until one is notified.
// session is the browser session that asks; past a cap it is ErrTooManyWaits.
func (h *Hub) WaitInventory(ctx context.Context, account, session, known string, maxWait time.Duration) (string, error) {
	if account == "" || session == "" || maxWait <= 0 || maxWait > MaxInventoryWait {
		return "", ErrInvalid
	}
	releaseSession, ok := h.hold("inventory-session:"+session, MaxSessionInventoryWaits)
	if !ok {
		return "", ErrTooManyWaits
	}
	defer releaseSession()
	releaseAccount, ok := h.hold("inventory-account:"+account, MaxAccountInventoryWaits)
	if !ok {
		return "", ErrTooManyWaits
	}
	defer releaseAccount()
	// Subscribe before reading, so a change between the read and the wait is not lost.
	w := h.newWaiter()
	defer w.close()
	w.watch(accountKey(account), appKey(account))
	deadline := time.NewTimer(maxWait)
	defer deadline.Stop()
	for {
		var generation string
		var teams []string
		if err := h.pool.QueryRow(ctx, `SELECT (coalesce(sum(generation),0)+coalesce((SELECT preferences_generation FROM paperboat.users WHERE id=$1),0))::text,ARRAY(`+teamKeys+` WHERE t.account_id=$1 AND t.active) FROM paperboat.account_topic_generations WHERE account_id=$1 AND topic IN ($2,$3)`, account, TopicInventory, TopicMachineUpdates).Scan(&generation, &teams); err != nil {
			return "", err
		}
		if generation != known {
			return generation, nil
		}
		for _, team := range teams {
			teams = append(teams, appPrefix+team)
		}
		if w.watch(teams...) {
			continue
		}
		select {
		case <-w.wake:
		case <-deadline.C:
			return known, nil
		case <-h.draining:
			return known, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// personalMachine is the predicate for the account's own live machines (the personal-machines list's: shared_access.go).
const personalMachine = `m.user_id=$1 AND m.owner_team_id IS NULL AND m.revoked_at IS NULL AND m.deleted_at IS NULL`

// watchedKeys lists what moves the account's topics besides its own key: its live personal machines, at most
// maxMachinesPer of them, and its teams.
func (h *Hub) watchedKeys(ctx context.Context, account string) ([]string, error) {
	rows, err := h.pool.Query(ctx, `(SELECT m.id FROM paperboat.user_machines m WHERE `+personalMachine+` LIMIT $2)
 UNION ALL `+teamKeys+` WHERE t.account_id=$1 AND t.active`, account, maxMachinesPer)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (h *Hub) changedAccount(ctx context.Context, account string, known map[string]int64) (map[string]int64, error) {
	rows, err := h.pool.Query(ctx, `SELECT topic,sum(generation)::bigint FROM (
 SELECT topic,generation FROM paperboat.account_topic_generations WHERE account_id=$1 AND topic = ANY($2::text[])
 UNION ALL SELECT g.topic,g.generation FROM paperboat.machine_topic_generations g
  JOIN paperboat.user_machines m ON m.id=g.machine_id WHERE `+personalMachine+` AND g.topic = ANY($2::text[])
 UNION ALL SELECT $3,preferences_generation FROM paperboat.users WHERE id=$1) g GROUP BY topic`, account, accountTopics, TopicPreferences)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changed := map[string]int64{}
	for rows.Next() {
		var topic string
		var generation int64
		if err := rows.Scan(&topic, &generation); err != nil {
			return nil, err
		}
		if knownGeneration, waited := known[topic]; waited && generation != knownGeneration {
			changed[topic] = generation
		}
	}
	return changed, rows.Err()
}

// NotifyPreferences says that the account's preferences_generation moved, in the transaction that moves it.
func NotifyPreferences(ctx context.Context, tx Execer, account string) error {
	_, err := tx.Exec(ctx, `SELECT pg_notify($1,$2)`, channel, appKey(account))
	return err
}

// appPrefix starts the keys of the topics no daemon hears (publish_tunnel_routes, PublishMachineUpdate,
// NotifyPreferences): "app:<account>" and "app:team:<id>".
const appPrefix = "app:"

func appKey(account string) string { return appPrefix + account }

// accountKey is the subscription key, and the notification payload, of an account's topics.
func accountKey(account string) string { return "account:" + account }

// teamKeys selects the keys of teams ("team:<id>", the payload of paperboat.publish_team_topics) from their members t, and
// that of everybody ("team:", migration 1366).
const teamKeys = `SELECT 'team:' UNION ALL SELECT 'team:'||t.team_id FROM paperboat.team_members t`

func (h *Hub) changed(ctx context.Context, current, known map[string]int64) (map[string]int64, error) {
	changed := map[string]int64{}
	for topic, generation := range current {
		if knownGeneration, waited := known[topic]; waited && generation > knownGeneration {
			changed[topic] = generation
		}
	}
	if knownGeneration, waited := known[TopicEdges]; waited {
		generation, err := h.edgesGeneration(ctx)
		if err != nil {
			return nil, err
		}
		if generation > knownGeneration {
			changed[TopicEdges] = generation
		}
	}
	return changed, nil
}

// NotifyEdges says that the generation of Paperboat's serving edges moved, in the transaction that moves it.
func NotifyEdges(ctx context.Context, tx Execer) error {
	_, err := tx.Exec(ctx, `SELECT pg_notify($1,$2)`, channel, TopicEdges)
	return err
}

func (h *Hub) edgesGeneration(ctx context.Context) (generation int64, err error) {
	if generation, ok := h.edges.Get(TopicEdges); ok {
		return generation, nil
	}
	store := h.edges.Begin(TopicEdges, TopicEdges)
	err = h.pool.QueryRow(ctx, `SELECT coalesce(max(generation),0) FROM paperboat.serving_edges WHERE scope_kind='managed'`).Scan(&generation)
	if err == nil {
		store(generation)
	}
	return generation, err
}

// current is every topic's generation for a machine of account, from memory while nothing it is made of changed. The
// caller has subscribed to the machine, the account and teams, so a change this answer does not have yet wakes it; it
// subscribes to the teams of the answer and asks again when those are others.
func (h *Hub) current(ctx context.Context, machineID, account string, teams []string) (generations, error) {
	if held, ok := h.known.Get(machineID); ok && held.account == account {
		return held, nil
	}
	store := h.known.Begin(machineID, append([]string{machineID, accountKey(account), IdentityKey(machineID)}, teams...)...)
	rows, err := h.pool.Query(ctx, `SELECT name,total FROM paperboat.waited_topics($1,$2)`, machineID, account)
	if err != nil {
		return generations{}, err
	}
	defer rows.Close()
	read := generations{account: account, topics: map[string]int64{}}
	for rows.Next() {
		var topic string
		var generation int64
		if err := rows.Scan(&topic, &generation); err != nil {
			return generations{}, err
		}
		if strings.HasPrefix(topic, "team:") {
			read.teams = append(read.teams, topic)
		} else {
			read.topics[topic] = generation
		}
	}
	if err := rows.Err(); err != nil {
		return generations{}, err
	}
	slices.Sort(read.teams)
	if slices.Equal(read.teams, teams) { // else a team it is made of may have changed unnoticed since Begin
		store(read)
	}
	return read, nil
}

// IdentityKey is notified when what a machine signs its requests with, its owner or whether it may still use them changes
// (migrations 781 and 782).
func IdentityKey(machineID string) string { return "identity:" + machineID }

// Watch is a subscription to one notification key (a payload of the machine_events channel) for a caller
// that must subscribe before it reads, so a change between its read and its wait is not lost.
type Watch struct {
	hub  *Hub
	wake chan struct{}
	stop func()
}

// Watch subscribes to key. The caller must Close it.
func (h *Hub) Watch(key string) *Watch {
	wake, stop := h.subscribe(key)
	return &Watch{hub: h, wake: wake, stop: stop}
}

// Close ends the subscription.
func (w *Watch) Close() { w.stop() }

// Watching reports whether a wait or Watch is registered on key: a caller that must act only once a waiter is
// really held (a test publishing after its waiters subscribed) polls it instead of sleeping.
func (h *Hub) Watching(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[key]) > 0
}

// Wait holds until the key was notified since Watch (or the last Wait): true. It returns false when maxWait
// passes or the server drains, and ctx's error if the request is abandoned.
func (w *Watch) Wait(ctx context.Context, maxWait time.Duration) (bool, error) {
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	select {
	case <-w.wake:
		return true, nil
	case <-timer.C:
		return false, nil
	case <-w.hub.draining:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
