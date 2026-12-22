package usage

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"
)

var ErrMeterInvalid = errors.New("usage meter is invalid")

type Meter struct {
	Node       string
	Epoch      string
	Counters   *Counters
	Queue      *Queue
	KeyID      string
	PrivateKey ed25519.PrivateKey
	Now        func() time.Time

	mu    sync.Mutex
	start map[Key]time.Time
	last  map[Key]uint64
	// MaxCounters bounds the counter map; 0 means the policy default.
	MaxCounters int

	evictions int
	lastEvict time.Time
	lastFull  time.Time
}

func (m *Meter) Record(environment, route string, revision uint64, ingress, egress uint64, authorityID string) error {
	if m == nil || m.Node == "" || m.Epoch == "" || environment == "" || route == "" || revision == 0 || m.Counters == nil || m.Queue == nil || m.KeyID == "" || len(m.PrivateKey) != ed25519.PrivateKeySize {
		return ErrMeterInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := m.keys(environment, route, 0, ingress, egress, authorityID)
	// Never refuse a stream because usage bookkeeping is full: counters are absolute, so a
	// key that cannot be queued yet loses nothing and is retried by Flush.
	if !m.Counters.canAdd(keys, m.counterLimit()) {
		m.makeRoom()
	}
	at := m.now()
	for _, key := range m.keys(environment, route, revision, ingress, egress, authorityID) {
		n := ingress
		if key.Direction == "egress" {
			n = egress
		}
		m.Counters.addAt(key, n, at)
	}
	return nil
}

// keys are the counters a record touches, one per non-zero direction.
func (m *Meter) keys(environment, route string, revision, ingress, egress uint64, authorityID string) []Key {
	epoch := m.Epoch
	// Scoped counters rotate by delivery window, so pruning an acknowledged old
	// counter cannot restart its absolute value under the same server identity.
	if authorityID != "" {
		epoch += ":" + strconv.FormatInt(m.now().Unix()/int64(DeliveryWindow/time.Second), 10)
	}
	// An evicted counter's route may resume; a new generation keeps it from restarting the
	// absolute value under the identity the server already knows.
	if m.evictions > 0 {
		epoch += ":e" + strconv.Itoa(m.evictions)
	}
	var keys []Key
	if ingress != 0 {
		keys = append(keys, Key{Authority: authorityID, Node: m.Node, Epoch: epoch, Environment: environment, Route: route, Revision: revision, Direction: "ingress"})
	}
	if egress != 0 {
		keys = append(keys, Key{Authority: authorityID, Node: m.Node, Epoch: epoch, Environment: environment, Route: route, Revision: revision, Direction: "egress"})
	}
	return keys
}

func (m *Meter) counterLimit() int {
	if m.MaxCounters > 0 {
		return m.MaxCounters
	}
	return MaxCounters
}

// CounterPressure reports the counters held and the limit, for the capacity alert.
func (m *Meter) CounterPressure() (held, limit int) {
	return m.Counters.len(), m.counterLimit()
}

// makeRoom drops delivered counters past the age window, then the oldest delivered ones down to
// 90% of the limit, at most once a second (the scan is O(counters)). With nothing delivered it
// frees nothing: the stream is still served.
func (m *Meter) makeRoom() {
	now := m.now()
	if now.Sub(m.lastEvict) < time.Second {
		return
	}
	m.lastEvict = now
	removed := m.Counters.pruneDelivered(now, m.Queue, m.last)
	if m.Counters.len() >= m.counterLimit() {
		removed = append(removed, m.Counters.evictDelivered(m.counterLimit()*9/10, m.last, m.Queue.pendingKeys())...)
		if len(removed) > 0 {
			m.evictions++
		}
	}
	for _, k := range removed {
		delete(m.last, k)
		delete(m.start, k)
	}
}

// Flush queues a report of everything counted and not yet reported.
func (m *Meter) Flush() error { return m.flush(true) }

// FlushDue queues the reports worth one now: every counter once per ReportEvery, and in between those that moved
// ReportBytes. A report costs the control plane a transaction and two durable rows, however few bytes it carries.
func (m *Meter) FlushDue() error { return m.flush(false) }

func (m *Meter) flush(all bool) error {
	if m == nil || m.Counters == nil || m.Queue == nil {
		return ErrMeterInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last == nil {
		m.last = make(map[Key]uint64)
	}
	if m.start == nil {
		m.start = make(map[Key]time.Time)
	}
	now := m.now()
	least := uint64(ReportBytes)
	if all || now.Sub(m.lastFull) >= ReportEvery {
		least, m.lastFull = 1, now
	}
	var enqueueErr error
	for _, record := range m.Counters.unreported(m.last, least) {
		end := record.ObservedAt
		if end.IsZero() {
			end = now
		}
		start := m.start[record.Key.counterIdentity()]
		if start.IsZero() || start.After(end) {
			start = end
		}
		operationID := meterOperationID(record.Key, record.Bytes)
		report, err := NewSignedReport(m.KeyID, m.PrivateKey, SignedDocument{OperationID: operationID, Key: record.Key, Bytes: record.Bytes, Start: start, End: end})
		if err != nil {
			return err
		}
		if err := m.Queue.EnqueueLatest(report); err != nil {
			// Full queue: keep the absolute counter, report the rest, retry this key next flush.
			enqueueErr = err
			continue
		}
		m.last[record.Key.counterIdentity()] = record.Bytes
		m.start[record.Key.counterIdentity()] = end
	}
	return enqueueErr
}

func meterOperationID(key Key, absolute uint64) string {
	canonical, _ := json.Marshal(struct {
		Key   Key    `json:"key"`
		Bytes uint64 `json:"bytes"`
	}{key, absolute})
	digest := sha256.Sum256(canonical)
	return "usage_" + hex.EncodeToString(digest[:16])
}

func (m *Meter) now() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}
