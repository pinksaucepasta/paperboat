// Package inspector captures the requests of a temporary tunnel, bounded in size, for viewing and replay.
package inspector

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Record is one sanitized daemon-local capture. Raw bytes are never part of
// this shape: only a replay reads them (Manager.fetchReplayable).
type Record struct {
	ID                 string
	ResourceID         string
	ResourceGeneration uint64
	RouteGeneration    uint64
	TargetGeneration   uint64
	Method             string
	URL                string
	URLTruncated       bool
	RequestHeaders     http.Header
	ResponseHeaders    http.Header
	HeadersTruncated   bool
	RequestBody        []byte
	RequestBodyState   CaptureState
	ResponseBody       []byte
	ResponseBodyState  CaptureState
	ResponseStatus     int
	ErrorCode          string
	State              CaptureState
	ReplayIneligible   string
	// ReplayOf is the capture this record replayed; empty for live traffic.
	ReplayOf  string
	StartedAt time.Time
	// RespondedAt is when the origin's response headers arrived; zero when it never answered.
	RespondedAt time.Time
	FinishedAt  time.Time
	// Cut: the answer was still running when it was recorded, so FinishedAt is not its end.
	Cut bool
	// RequestBytes and ResponseBytes are the whole bodies' sizes as sent, however much of them was kept.
	RequestBytes   int64
	ResponseBytes  int64
	EstimatedBytes int64
}

// OpenRequest is a request the origin has not finished answering.
type OpenRequest struct {
	ID        string    `json:"id"`
	Method    string    `json:"method"`
	URL       string    `json:"url"`
	StartedAt time.Time `json:"started_at"`
}

// Page is one bounded retrieval result with the resource's current capture state.
type Page struct {
	Records    []Record
	NextCursor string
	Open       []OpenRequest
	// Missed counts the requests that were forwarded but not captured because too many ran at once.
	Missed  int64
	Enabled bool
	Bodies  bool
	Raw     bool
}

// CompletedCapture is the input consumed by Finish. Bodies are raw tapped
// bytes (already bounded by the caller); Finish redacts and enforces caps.
// Truncated flags come from the bounded tap; Unsupported marks streams such as
// WebSocket upgrades or non-JSON bodies for redacted display.
type CompletedCapture struct {
	Method              string
	RawURL              string
	RequestHeaders      http.Header
	ResponseHeaders     http.Header
	RequestBody         []byte
	RequestTruncated    bool
	RequestUnsupported  bool
	RequestIncomplete   bool
	ResponseBody        []byte
	ResponseTruncated   bool
	ResponseUnsupported bool
	ResponseStatus      int
	ErrorCode           string
	ResourceGeneration  uint64
	RouteGeneration     uint64
	TargetGeneration    uint64
	StartedAt           time.Time
	RespondedAt         time.Time
	FinishedAt          time.Time
	Cut                 bool
	RequestBytes        int64
	ResponseBytes       int64
	// RawRequest is the exact raw request bytes for future replay. It is
	// stored separately, never returned by List/Get. Nil when raw mode is off.
	RawRequest   []byte
	RawTruncated bool
	// ReplayOf names the original capture when this exchange is a replay.
	ReplayOf string
}

// Pending is one in-flight capture slot. Its buffers count against the
// in-flight byte budget as they fill, until Finish or Abandon releases it.
type Pending struct {
	mu                 sync.Mutex
	ID                 string
	ResourceID         string
	StartedAt          time.Time
	policy             ResourcePolicy
	policyEpoch        uint64
	inflight           *atomic.Int64 // the store's in-flight bytes, shared by every tap
	method, url        string
	ResourceGeneration uint64
	RouteGeneration    uint64
	TargetGeneration   uint64
	taps               []*BodyTap
	closed             bool
}

// Describe names the request, so a reader sees it while it is still running.
func (p *Pending) Describe(method, rawURL string) {
	url, _ := SanitizeURL(rawURL)
	p.mu.Lock()
	p.method, p.url = method, url
	p.mu.Unlock()
}

func (p *Pending) registerTap(tap *BodyTap) *BodyTap {
	if p == nil {
		return tap
	}
	p.mu.Lock()
	if p.closed {
		tap.release()
	} else {
		p.taps = append(p.taps, tap)
	}
	p.mu.Unlock()
	return tap
}

func (p *Pending) releaseTaps() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	taps := p.taps
	p.taps = nil
	p.mu.Unlock()
	for _, tap := range taps {
		tap.release()
	}
}

type resourceUsage struct {
	bytes    int64
	count    int
	inflight int
	ids      []string
}

// Store is the single daemon-local in-memory capture ring. It never contacts
// the network, and a restart (new Store) deletes all captures; only the
// owner's capture policies are written to disk (RestorePolicies). All methods are safe for concurrent use.
type Store struct {
	mu           sync.Mutex
	build        sync.Mutex // one record is decoded at a time, outside mu so that other requests never wait for it
	now          func() time.Time
	policies     map[string]ResourcePolicy
	policyPath   string      // set by RestorePolicies; empty keeps policies in memory only
	running      func() bool // set by SaveWhile; nil saves always
	policyEpochs map[string]uint64
	pending      map[string]*Pending
	records      map[string]*Record
	order        []string
	usage        map[string]*resourceUsage
	missed       map[string]int64
	raw          map[string][]byte // exact request bytes of the replayable records
	daemonBytes  int64
	inflight     atomic.Int64 // bytes held by the taps of running requests
	expiry       time.Time    // no pending capture or record ends before it; zero when there is none
	reads        chan struct{}
	wake         chan struct{}
}

func NewStore() *Store {
	return &Store{
		now:          serverclock.Now,
		policies:     make(map[string]ResourcePolicy),
		policyEpochs: make(map[string]uint64),
		pending:      make(map[string]*Pending),
		records:      make(map[string]*Record),
		usage:        make(map[string]*resourceUsage),
		missed:       make(map[string]int64),
		raw:          make(map[string][]byte),
		reads:        make(chan struct{}, MaxConcurrentReads),
		wake:         make(chan struct{}, 1),
	}
}

func newCaptureID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("inspector: crypto/rand unavailable")
	}
	return hex.EncodeToString(b[:])
}

func (s *Store) currentTime() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return serverclock.Now().UTC()
}

func (s *Store) resourceUsageLocked(resourceID string) *resourceUsage {
	u, ok := s.usage[resourceID]
	if !ok {
		u = &resourceUsage{}
		s.usage[resourceID] = u
	}
	return u
}

// SetPolicy installs or replaces the explicit per-resource opt-in. Disabling
// stops new captures; already stored records remain until expiry or Revoke.
func (s *Store) SetPolicy(resourceID string, policy ResourcePolicy) error {
	if !validResourceID(resourceID) {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.policies[resourceID]; !exists && len(s.policies) >= DaemonMaxRecords {
		return ErrDropped
	}
	s.policyEpochs[resourceID]++
	s.policies[resourceID] = policy
	return s.savePoliciesLocked()
}

// Revoke immediately denies retrieval and purges every record, raw entry and
// in-flight reservation for the resource, and drops its stored policy from the
// policy file. The returned error is the policy file rewrite; the in-memory
// revoke has already happened when it is non-nil.
func (s *Store) Revoke(resourceID string) error {
	if !validResourceID(resourceID) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policyEpochs[resourceID]++
	if u, ok := s.usage[resourceID]; ok {
		for _, id := range u.ids {
			if record, ok := s.records[id]; ok {
				s.daemonBytes -= record.EstimatedBytes
				delete(s.records, id)
				delete(s.raw, id)
			}
		}
		for id, pending := range s.pending {
			if pending.ResourceID == resourceID {
				pending.releaseTaps()
				delete(s.pending, id)
			}
		}
		delete(s.usage, resourceID)
	}
	delete(s.missed, resourceID)
	delete(s.policies, resourceID)
	delete(s.policyEpochs, resourceID)
	s.compactOrderLocked()
	return s.savePoliciesLocked()
}

func (s *Store) compactOrderLocked() {
	kept := s.order[:0]
	for _, id := range s.order {
		if _, ok := s.records[id]; ok {
			kept = append(kept, id)
		}
	}
	s.order = kept
}

// Enabled reports whether new captures are accepted for the resource.
func (s *Store) Enabled(resourceID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	policy, ok := s.policies[resourceID]
	return ok && policy.Enabled && !policy.Revoked
}

// TryBegin reserves one in-flight capture slot without blocking forwarding.
// It returns ErrDisabled when capture is not enabled and ErrDropped when too
// many captured requests are already running. Callers must proceed with
// forwarding in both cases and must call Finish or Abandon exactly once on
// success. A slot reserves no bytes: its taps charge what they hold, and stop
// keeping bytes when the in-flight budget is full.
func (s *Store) TryBegin(resourceID string) (*Pending, error) {
	now := s.currentTime()
	s.mu.Lock()
	defer s.mu.Unlock()
	policy, ok := s.policies[resourceID]
	if !ok || !policy.Enabled || policy.Revoked {
		return nil, ErrDisabled
	}
	s.expireLocked(now)
	u := s.resourceUsageLocked(resourceID)
	if len(s.pending) >= WorkQueueDaemonMax || u.inflight >= WorkQueueResourceMax {
		s.missed[resourceID]++
		s.cleanupUsageLocked(resourceID, u)
		return nil, ErrDropped
	}
	pending := &Pending{
		ID:                 newCaptureID(),
		ResourceID:         resourceID,
		StartedAt:          now,
		policy:             policy,
		inflight:           &s.inflight,
		policyEpoch:        s.policyEpochs[resourceID],
		ResourceGeneration: policy.ResourceGeneration,
		RouteGeneration:    policy.RouteGeneration,
		TargetGeneration:   policy.TargetGeneration,
	}
	u.inflight++
	s.pending[pending.ID] = pending
	s.expiresLocked(now.Add(PendingRetention))
	return pending, nil
}

// Abandon releases an in-flight slot without storing a record, e.g. when the
// forwarded exchange never produced a parsable request.
func (s *Store) Abandon(pending *Pending) {
	if pending == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releasePendingLocked(pending)
}

// releasePendingLocked releases exactly the reservation originally admitted.
// Late/double completion after expiry, revocation, or re-enable is a no-op.
func (s *Store) releasePendingLocked(pending *Pending) bool {
	active, ok := s.pending[pending.ID]
	if !ok || active != pending {
		return false
	}
	delete(s.pending, pending.ID)
	pending.releaseTaps()
	u, ok := s.usage[pending.ResourceID]
	if !ok {
		return false
	}
	if u.inflight > 0 {
		u.inflight--
	}
	s.cleanupUsageLocked(pending.ResourceID, u)
	return true
}

func (s *Store) cleanupUsageLocked(resourceID string, usage *resourceUsage) {
	if usage != nil && usage.count == 0 && usage.inflight == 0 {
		delete(s.usage, resourceID)
	}
}

// Finish sanitizes a completed exchange and stores it subject to budgets. It
// releases the in-flight slot in all cases. Over-budget inserts evict the
// oldest stored records in the exceeded scope. Forwarding has already
// completed by this point, so dropping never blocks traffic.
func (s *Store) Finish(pending *Pending, completed CompletedCapture) (*Record, error) {
	if pending == nil {
		return nil, ErrInvalid
	}
	now := s.currentTime()
	s.mu.Lock()
	policy, err := s.admittedLocked(pending, now)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	s.build.Lock()
	record := buildRecord(pending, policy, completed, now)
	s.build.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	// The capture may have been revoked or switched off while the record was built.
	if _, err := s.admittedLocked(pending, now); err != nil {
		return nil, err
	}
	s.releasePendingLocked(pending)
	if record.EstimatedBytes > ResourceMaxBytes {
		return nil, ErrDropped
	}
	s.evictForInsertLocked(pending.ResourceID, record.EstimatedBytes)
	u := s.resourceUsageLocked(pending.ResourceID)
	s.records[record.ID] = record
	s.order = append(s.order, record.ID)
	u.bytes += record.EstimatedBytes
	u.count++
	u.ids = append(u.ids, record.ID)
	s.daemonBytes += record.EstimatedBytes
	if record.ReplayIneligible == "" {
		// Finish consumes RawRequest, normally transferred from BodyTap.Take,
		// so retaining it does not create a second full raw buffer.
		s.raw[record.ID] = completed.RawRequest
	}
	s.expiresLocked(record.StartedAt.Add(Retention))
	return record, nil
}

// admittedLocked returns the policy a pending capture runs under, or releases it when it ended.
func (s *Store) admittedLocked(pending *Pending, now time.Time) (ResourcePolicy, error) {
	if s.pending[pending.ID] != pending {
		return ResourcePolicy{}, ErrDisabled
	}
	if !now.Before(pending.StartedAt.Add(PendingRetention)) {
		s.releasePendingLocked(pending)
		return ResourcePolicy{}, ErrExpired
	}
	policy, ok := s.policies[pending.ResourceID]
	if !ok || !policy.Enabled || policy.Revoked || pending.policyEpoch != s.policyEpochs[pending.ResourceID] {
		s.releasePendingLocked(pending)
		return ResourcePolicy{}, ErrDisabled
	}
	return policy, nil
}

// evictForInsertLocked removes the oldest stored records in the exceeded scope
// until the new record fits.
func (s *Store) evictForInsertLocked(resourceID string, need int64) {
	for len(s.order) > 0 && (len(s.records) >= DaemonMaxRecords || s.daemonBytes+need > DaemonMaxBytes) {
		s.removeRecordLocked(s.order[0])
	}
	if u, ok := s.usage[resourceID]; ok {
		for len(u.ids) > 0 && (u.count >= ResourceMaxRecords || u.bytes+need > ResourceMaxBytes) {
			s.removeRecordLocked(u.ids[0])
		}
	}
}

func (s *Store) removeRecordLocked(id string) {
	record, ok := s.records[id]
	if !ok {
		return
	}
	delete(s.records, id)
	delete(s.raw, id)
	s.daemonBytes -= record.EstimatedBytes
	if u, ok := s.usage[record.ResourceID]; ok {
		u.bytes -= record.EstimatedBytes
		u.count--
		for i, candidate := range u.ids {
			if candidate == id {
				u.ids = append(u.ids[:i], u.ids[i+1:]...)
				break
			}
		}
		s.cleanupUsageLocked(record.ResourceID, u)
	}
	for i, candidate := range s.order {
		if candidate == id {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}

// expireLocked ends the captures and records past their retention. It scans
// only when something may have ended, so that a request costs no scan.
func (s *Store) expireLocked(now time.Time) {
	if s.expiry.IsZero() || now.Before(s.expiry) {
		return
	}
	s.expiry = time.Time{}
	for _, pending := range s.pending {
		if end := pending.StartedAt.Add(PendingRetention); now.Before(end) {
			s.expiresLocked(end)
		} else {
			s.releasePendingLocked(pending)
		}
	}
	for id, record := range s.records {
		if end := record.StartedAt.Add(Retention); now.Before(end) {
			s.expiresLocked(end)
		} else {
			s.removeRecordLocked(id)
		}
	}
}

// expiresLocked notes that something ends at end, and wakes Run when that is sooner than it knew.
func (s *Store) expiresLocked(end time.Time) {
	if !s.expiry.IsZero() && !end.Before(s.expiry) {
		return
	}
	s.expiry = end
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Store) purgeLocked() {
	for _, pending := range s.pending {
		pending.releaseTaps()
	}
	s.policies = make(map[string]ResourcePolicy)
	s.policyEpochs = make(map[string]uint64)
	s.pending = make(map[string]*Pending)
	s.records = make(map[string]*Record)
	s.order = nil
	s.usage = make(map[string]*resourceUsage)
	s.missed = make(map[string]int64)
	s.raw = make(map[string][]byte)
	s.daemonBytes, s.expiry = 0, time.Time{}
}

// Run performs exact-deadline cleanup while the daemon is otherwise idle.
// NewStore starts no background work; cancellation purges daemon-local state.
func (s *Store) Run(ctx context.Context) {
	if ctx == nil {
		return
	}
	for {
		s.mu.Lock()
		now := s.currentTime()
		s.expireLocked(now)
		next := s.expiry
		s.mu.Unlock()
		wait := time.Hour
		if !next.IsZero() {
			wait = next.Sub(now)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			s.mu.Lock()
			s.purgeLocked()
			s.mu.Unlock()
			return
		case <-s.wake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		}
	}
}

// authorizeRetrieval enforces action separation, revocation, freshness and
// generation fencing. Viewers never pass; inspect opens List/Get and replay
// opens the raw request.
func (s *Store) authorizeRetrieval(credential Credential, want Action) (ResourcePolicy, error) {
	now := s.currentTime()
	if !validResourceID(credential.ResourceID) || credential.PrincipalID == "" {
		return ResourcePolicy{}, ErrInvalid
	}
	if credential.Action != want {
		return ResourcePolicy{}, ErrForbidden
	}
	if credential.AuthorityReadAt.IsZero() || credential.ExpiresAt.IsZero() ||
		!credential.ExpiresAt.After(now) || now.Sub(credential.AuthorityReadAt) > AuthorityFreshness {
		return ResourcePolicy{}, ErrStaleAuthority
	}
	policy, ok := s.policies[credential.ResourceID]
	if !ok {
		// Capture was never enabled for this resource, or its captures were purged.
		return ResourcePolicy{}, ErrDisabled
	}
	if policy.Revoked {
		return ResourcePolicy{}, ErrStaleAuthority
	}
	// A newer generation (the route was changed since capture was switched on) may read: staleRecord hides what was
	// captured before the change.
	if credential.ResourceGeneration < policy.ResourceGeneration || credential.RouteGeneration < policy.RouteGeneration || credential.TargetGeneration < policy.TargetGeneration {
		return ResourcePolicy{}, ErrStaleGeneration
	}
	return policy, nil
}

func (s *Store) acquireRead(ctx context.Context) error {
	select {
	case s.reads <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(SlowReadTimeout):
		return ErrTooManyReads
	}
}

func (s *Store) releaseRead() {
	select {
	case <-s.reads:
	default:
	}
}

// MinSizes leaves out of a page the records whose bodies are smaller.
type MinSizes struct{ Request, Response int64 }

// List returns one bounded page of sanitized records oldest-first. Raw bytes
// are never included.
func (s *Store) List(ctx context.Context, credential Credential, cursor string, limit int) (Page, error) {
	return s.ListFrom(ctx, credential, cursor, limit, MinSizes{})
}

// ListFrom is List for records of at least the given sizes.
func (s *Store) ListFrom(ctx context.Context, credential Credential, cursor string, limit int, least MinSizes) (Page, error) {
	if ctx == nil {
		return Page{}, ErrInvalid
	}
	if limit <= 0 || limit > RetrievalMaxRecords {
		return Page{}, ErrInvalid
	}
	if err := s.acquireRead(ctx); err != nil {
		return Page{}, err
	}
	defer s.releaseRead()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	s.expireLocked(now)
	policy, err := s.authorizeRetrieval(credential, ActionInspect)
	if err != nil {
		return Page{}, err
	}
	// Pages follow the order records were stored (when each exchange
	// finished), so a cursor never skips a record that started earlier but
	// finished later than the last one a reader saw.
	ordered := make([]*Record, 0, len(s.records))
	for _, id := range s.order {
		record := s.records[id]
		if record == nil || record.ResourceID != credential.ResourceID || staleRecord(record, credential) {
			continue
		}
		ordered = append(ordered, record)
	}
	start := 0
	if cursor != "" {
		found := false
		for i, record := range ordered {
			if record.ID == cursor {
				start = i + 1
				found = true
				break
			}
		}
		if !found {
			return Page{}, ErrInvalid
		}
	}
	page := Page{Open: s.openLocked(credential.ResourceID), Missed: s.missed[credential.ResourceID], Enabled: policy.Enabled, Bodies: policy.CaptureRequestBody || policy.CaptureResponseBody, Raw: policy.CaptureRaw}
	var bytes int64
	for _, record := range ordered[start:] {
		if record.RequestBytes < least.Request || record.ResponseBytes < least.Response {
			continue
		}
		if len(page.Records) >= limit {
			page.NextCursor = page.Records[len(page.Records)-1].ID
			break
		}
		if len(page.Records) > 0 && bytes+record.EstimatedBytes > RetrievalMaxBytes {
			page.NextCursor = page.Records[len(page.Records)-1].ID
			break
		}
		page.Records = append(page.Records, *record)
		bytes += record.EstimatedBytes
	}
	return page, nil
}

// openLocked lists the resource's running requests, oldest first.
func (s *Store) openLocked(resourceID string) []OpenRequest {
	open := []OpenRequest{}
	for _, pending := range s.pending {
		if pending.ResourceID != resourceID {
			continue
		}
		pending.mu.Lock()
		if pending.method != "" {
			open = append(open, OpenRequest{ID: pending.ID, Method: pending.method, URL: pending.url, StartedAt: pending.StartedAt})
		}
		pending.mu.Unlock()
	}
	slices.SortFunc(open, func(a, b OpenRequest) int { return a.StartedAt.Compare(b.StartedAt) })
	return open
}

func staleRecord(record *Record, credential Credential) bool {
	if credential.ResourceGeneration != 0 && record.ResourceGeneration != credential.ResourceGeneration {
		return true
	}
	if credential.RouteGeneration != 0 && record.RouteGeneration != credential.RouteGeneration {
		return true
	}
	if credential.TargetGeneration != 0 && record.TargetGeneration != credential.TargetGeneration {
		return true
	}
	return false
}

// Get returns one sanitized record without raw bytes.
func (s *Store) Get(ctx context.Context, credential Credential, id string) (Record, error) {
	if ctx == nil || id == "" {
		return Record{}, ErrInvalid
	}
	if err := s.acquireRead(ctx); err != nil {
		return Record{}, err
	}
	defer s.releaseRead()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.currentTime()
	s.expireLocked(now)
	if _, err := s.authorizeRetrieval(credential, ActionInspect); err != nil {
		return Record{}, err
	}
	record, ok := s.records[id]
	if !ok || record.ResourceID != credential.ResourceID {
		return Record{}, ErrNotFound
	}
	if staleRecord(record, credential) {
		return Record{}, ErrStaleGeneration
	}
	return *record, nil
}

// Stats reports current daemon and per-resource usage for tests and status.
type Stats struct {
	DaemonBytes   int64
	DaemonRecords int
	ResourceBytes map[string]int64
}

func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireLocked(s.currentTime())
	out := Stats{DaemonBytes: s.daemonBytes + s.inflight.Load(), DaemonRecords: len(s.records) + len(s.pending), ResourceBytes: make(map[string]int64)}
	for id, u := range s.usage {
		out.ResourceBytes[id] = u.bytes
	}
	return out
}
