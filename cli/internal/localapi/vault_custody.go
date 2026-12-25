package localapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

const VaultCustodyLifetime = 15 * time.Minute
const vaultCustodyLeaseLifetime = 2 * time.Minute
const vaultCustodyMaximumEntries = 4
const vaultCustodyMaximumValueBytes = config.PasswordVaultRecordMaximumBytes

// vaultCustodyMaximumBytes is one record at its limit and 64 MiB for the other vaults.
const vaultCustodyMaximumBytes = vaultCustodyMaximumValueBytes + 64<<20
const vaultCustodyReferencePrefix = "environment-password-vault-v2-"

var ErrVaultCustodyStale = errors.New("ENV vault memory custody changed; unlock again")
var ErrVaultCustodyInvalid = errors.New("invalid ENV vault memory custody request")
var ErrVaultCustodyLimit = errors.New("ENV vault memory custody limit reached")

type VaultCustodyRequest struct {
	Reference  string `json:"reference"`
	Operation  string `json:"operation"`
	Generation uint64 `json:"generation"`
	Value      []byte `json:"value,omitempty"`
	Unlock     bool   `json:"unlock,omitempty"`
	Lease      string `json:"lease,omitempty"`
	SessionID  string `json:"session_id"`
}
type VaultCustodyResponse struct {
	Generation uint64    `json:"generation"`
	Value      []byte    `json:"value,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`
	Lease      string    `json:"lease,omitempty"`
}
type vaultCustodyEntry struct {
	record       config.PasswordVaultRecord
	size         int
	present      bool
	generation   uint64
	session      string
	expires      time.Time
	locked       time.Time // since when it holds no keys, while expires is zero
	lease        string
	leaseExpires time.Time
	changed      chan struct{}
}

// VaultCustodyStore belongs only to the user daemon. No persistence, runtime
// projection, diagnostics or background refresh can obtain its key payloads.
type VaultCustodyStore struct {
	mu       sync.Mutex
	entries  map[string]*vaultCustodyEntry
	timer    *time.Timer
	ttl      time.Duration
	leaseTTL time.Duration
	closed   bool
}

func NewVaultCustodyStore() *VaultCustodyStore {
	return newVaultCustodyStore(VaultCustodyLifetime, vaultCustodyLeaseLifetime)
}
func newVaultCustodyStore(ttl, leaseTTL time.Duration) *VaultCustodyStore {
	return &VaultCustodyStore{entries: make(map[string]*vaultCustodyEntry), ttl: ttl, leaseTTL: leaseTTL}
}
func validVaultCustodyReference(ref string) bool {
	if !strings.HasPrefix(ref, vaultCustodyReferencePrefix) {
		return false
	}
	suffix := strings.TrimPrefix(ref, vaultCustodyReferencePrefix)
	if len(suffix) != 32 {
		return false
	}
	for _, c := range suffix {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func validVaultCustodySession(session string) bool {
	if len(session) < 1 || len(session) > 256 {
		return false
	}
	for _, c := range session {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
func clearVaultCustodyRecord(record *config.PasswordVaultRecord) {
	record.Clear()
	clear(record.Envelope)
	if record.Pending != nil {
		clear(record.Pending.Envelope)
	}
	if record.Operation != nil {
		clear(record.Operation.Request)
	}
	*record = config.PasswordVaultRecord{}
}
func (s *VaultCustodyStore) invalidateLeaseLocked(e *vaultCustodyEntry) {
	e.lease = ""
	e.leaseExpires = time.Time{}
	close(e.changed)
	e.changed = make(chan struct{})
}
func (s *VaultCustodyStore) extendLeaseLocked(e *vaultCustodyEntry) {
	e.leaseExpires = time.Now().Add(s.leaseTTL)
	if !e.expires.IsZero() && e.expires.Before(e.leaseExpires) {
		e.leaseExpires = e.expires
	}
}
func (s *VaultCustodyStore) lockEntryLocked(e *vaultCustodyEntry) {
	e.record.Clear()
	e.expires = time.Time{}
	e.locked = time.Now()
	e.generation++
	s.invalidateLeaseLocked(e)
}

// makeRoomLocked wipes and drops the vault locked longest, other than keep; false when all are unlocked or in use.
// A locked vault still answers with its record without keys, so it stays until its room is needed, one with unfinished
// work the longest. It comes back empty, under a new generation.
func (s *VaultCustodyStore) makeRoomLocked(keep *vaultCustodyEntry) bool {
	unfinished := func(e *vaultCustodyEntry) bool { return e.record.Pending != nil || e.record.Operation != nil }
	var oldest string
	for ref, e := range s.entries {
		if e == keep || !e.expires.IsZero() || e.lease != "" {
			continue
		}
		was := s.entries[oldest]
		if was == nil || unfinished(was) && !unfinished(e) ||
			unfinished(was) == unfinished(e) && e.locked.Before(was.locked) {
			oldest = ref
		}
	}
	e := s.entries[oldest]
	if e == nil {
		return false
	}
	clearVaultCustodyRecord(&e.record)
	s.invalidateLeaseLocked(e)
	delete(s.entries, oldest)
	return true
}
func (s *VaultCustodyStore) expireLocked(now time.Time) {
	for _, e := range s.entries {
		if !e.expires.IsZero() && !now.Before(e.expires) {
			s.lockEntryLocked(e)
		} else if !e.leaseExpires.IsZero() && !now.Before(e.leaseExpires) {
			e.generation++
			s.invalidateLeaseLocked(e)
		}
	}
}
func (s *VaultCustodyStore) scheduleLocked() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if s.closed {
		return
	}
	var next time.Time
	for _, e := range s.entries {
		for _, deadline := range []time.Time{e.expires, e.leaseExpires} {
			if !deadline.IsZero() && (next.IsZero() || deadline.Before(next)) {
				next = deadline
			}
		}
	}
	if next.IsZero() {
		return
	}
	s.timer = time.AfterFunc(time.Until(next), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed {
			return
		}
		s.expireLocked(time.Now())
		s.scheduleLocked()
	})
}
func (s *VaultCustodyStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	for _, e := range s.entries {
		clearVaultCustodyRecord(&e.record)
		e.size = 0
		e.present = false
		e.generation++
		s.invalidateLeaseLocked(e)
	}
	return nil
}
func (s *VaultCustodyStore) Handle(ctx context.Context, req VaultCustodyRequest) (VaultCustodyResponse, error) {
	if ctx == nil || !validVaultCustodyReference(req.Reference) || !validVaultCustodySession(req.SessionID) || len(req.Value) > vaultCustodyMaximumValueBytes || req.Unlock && req.Operation != "put" || len(req.Value) > 0 && req.Operation != "put" {
		return VaultCustodyResponse{}, ErrVaultCustodyInvalid
	}
	for {
		if err := ctx.Err(); err != nil {
			return VaultCustodyResponse{}, err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return VaultCustodyResponse{}, ErrVaultCustodyStale
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return VaultCustodyResponse{}, err
		}
		s.expireLocked(time.Now())
		e := s.entries[req.Reference]
		if e == nil {
			if req.Operation != "get" && req.Operation != "begin" {
				s.mu.Unlock()
				return VaultCustodyResponse{}, ErrVaultCustodyStale
			}
			if len(s.entries) >= vaultCustodyMaximumEntries && !s.makeRoomLocked(nil) {
				s.mu.Unlock()
				return VaultCustodyResponse{}, ErrVaultCustodyLimit
			}
			var seed [8]byte
			if _, err := rand.Read(seed[:]); err != nil {
				s.mu.Unlock()
				return VaultCustodyResponse{}, ErrVaultCustodyInvalid
			}
			generation := binary.BigEndian.Uint64(seed[:]) & ((1 << 52) - 1)
			clear(seed[:])
			if generation == 0 {
				generation = 1
			}
			e = &vaultCustodyEntry{generation: generation, session: req.SessionID, locked: time.Now(), changed: make(chan struct{})}
			s.entries[req.Reference] = e
		}
		if e.session != req.SessionID {
			if req.Operation != "get" && req.Operation != "begin" {
				s.mu.Unlock()
				return VaultCustodyResponse{}, ErrVaultCustodyStale
			}
			clearVaultCustodyRecord(&e.record)
			e.size = 0
			e.present = false
			e.session = req.SessionID
			s.lockEntryLocked(e)
		}
		if req.Lease != "" && req.Lease != e.lease {
			s.mu.Unlock()
			return VaultCustodyResponse{}, ErrVaultCustodyStale
		}
		if req.Operation == "begin" && e.lease != "" {
			changed := e.changed
			s.scheduleLocked()
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return VaultCustodyResponse{}, ctx.Err()
			case <-changed:
				continue
			}
		}
		response, err := s.handleLocked(ctx, e, req)
		s.scheduleLocked()
		s.mu.Unlock()
		return response, err
	}
}
func (s *VaultCustodyStore) handleLocked(ctx context.Context, e *vaultCustodyEntry, req VaultCustodyRequest) (VaultCustodyResponse, error) {
	response := func() (VaultCustodyResponse, error) {
		out := VaultCustodyResponse{Generation: e.generation, ExpiresAt: e.expires}
		if req.Lease != "" {
			out.Lease = e.lease
		}
		if e.present {
			raw, err := json.Marshal(struct {
				Version int `json:"version"`
				config.PasswordVaultRecord
			}{1, e.record})
			if err != nil {
				return VaultCustodyResponse{}, ErrVaultCustodyInvalid
			}
			out.Value = raw
		}
		return out, nil
	}
	switch req.Operation {
	case "get":
		return response()
	case "begin":
		if req.Lease != "" {
			return VaultCustodyResponse{}, ErrVaultCustodyInvalid
		}
		var token [32]byte
		if _, err := rand.Read(token[:]); err != nil {
			return VaultCustodyResponse{}, ErrVaultCustodyInvalid
		}
		e.lease = hex.EncodeToString(token[:])
		clear(token[:])
		s.extendLeaseLocked(e)
		return VaultCustodyResponse{Generation: e.generation, ExpiresAt: e.expires, Lease: e.lease}, nil
	case "renew":
		if req.Lease == "" {
			return VaultCustodyResponse{}, ErrVaultCustodyStale
		}
		s.extendLeaseLocked(e)
		return VaultCustodyResponse{Generation: e.generation, ExpiresAt: e.expires, Lease: e.lease}, nil
	case "end":
		if req.Lease == "" {
			return VaultCustodyResponse{}, ErrVaultCustodyStale
		}
		s.invalidateLeaseLocked(e)
		return VaultCustodyResponse{Generation: e.generation, ExpiresAt: e.expires}, nil
	case "lock":
		s.lockEntryLocked(e)
		return VaultCustodyResponse{Generation: e.generation}, nil
	case "remove":
		clearVaultCustodyRecord(&e.record)
		e.size = 0
		e.present = false
		s.lockEntryLocked(e)
		return VaultCustodyResponse{Generation: e.generation}, nil
	case "put":
		if req.Generation != e.generation || e.lease != "" && req.Lease != e.lease {
			return VaultCustodyResponse{}, ErrVaultCustodyStale
		}
		record, err := validateVaultCustodyRecord(req.Reference, req.Value)
		if err != nil {
			return VaultCustodyResponse{}, ErrVaultCustodyInvalid
		}
		accepted := false
		defer func() {
			if !accepted {
				clearVaultCustodyRecord(&record)
			}
		}()
		if err := ctx.Err(); err != nil {
			return VaultCustodyResponse{}, err
		}
		s.expireLocked(time.Now())
		if req.Generation != e.generation || req.Lease != "" && req.Lease != e.lease || e.lease != "" && req.Lease != e.lease {
			return VaultCustodyResponse{}, ErrVaultCustodyStale
		}
		hasPayload := len(record.Payload) > 0 || record.Pending != nil && len(record.Pending.Payload) > 0
		if req.Unlock && !hasPayload {
			return VaultCustodyResponse{}, ErrVaultCustodyInvalid
		}
		if hasPayload && !req.Unlock && e.expires.IsZero() {
			return VaultCustodyResponse{}, ErrVaultCustodyStale
		}
		held := func() (total int) {
			for _, other := range s.entries {
				if other != e {
					total += other.size
				}
			}
			return total
		}
		for held()+len(req.Value) > vaultCustodyMaximumBytes {
			if !s.makeRoomLocked(e) {
				return VaultCustodyResponse{}, ErrVaultCustodyLimit
			}
		}
		clearVaultCustodyRecord(&e.record)
		e.record = record
		e.present = true
		e.size = len(req.Value)
		e.generation++
		accepted = true
		if req.Unlock {
			e.expires = time.Now().Add(s.ttl)
		}
		if !hasPayload {
			e.expires, e.locked = time.Time{}, time.Now()
		}
		return VaultCustodyResponse{Generation: e.generation, ExpiresAt: e.expires, Lease: e.lease}, nil
	default:
		return VaultCustodyResponse{}, ErrVaultCustodyInvalid
	}
}

type vaultValidationMemory struct {
	ref   string
	value []byte
}

func (*vaultValidationMemory) EnvironmentSecureStore() {}
func (s *vaultValidationMemory) Get(ref string) (string, error) {
	if ref != s.ref {
		return "", config.ErrSecretNotFound
	}
	return string(s.value), nil
}
func (s *vaultValidationMemory) Set(ref, value string) error { return ErrVaultCustodyInvalid }
func (s *vaultValidationMemory) Delete(ref string) error     { return ErrVaultCustodyInvalid }
func validateVaultCustodyRecord(ref string, value []byte) (config.PasswordVaultRecord, error) {
	if len(value) == 0 || len(value) > vaultCustodyMaximumValueBytes {
		return config.PasswordVaultRecord{}, ErrVaultCustodyInvalid
	}
	var record struct {
		Version int `json:"version"`
		config.PasswordVaultRecord
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&record) != nil || record.Version != 1 {
		clearVaultCustodyRecord(&record.PasswordVaultRecord)
		return config.PasswordVaultRecord{}, ErrVaultCustodyInvalid
	}
	issuer, account := record.Head.Issuer, record.Head.AccountID
	if issuer == "" && record.Pending != nil {
		issuer, account = record.Pending.Head.Issuer, record.Pending.Head.AccountID
	}
	clearVaultCustodyRecord(&record.PasswordVaultRecord)
	store := config.ProfileStore{Path: "memory-only", Secrets: &vaultValidationMemory{ref: ref, value: value}}
	return store.LoadPasswordVault(issuer, account)
}

// VaultCustodyHandoff carries custody, in memory only, from a daemon being replaced to its successor
// (pb update, pb install, pb login binding), so an unlocked vault stays unlocked across the restart.
type VaultCustodyHandoff struct {
	Operation string                     `json:"operation"`
	Entries   []VaultCustodyHandoffEntry `json:"entries,omitempty"`
}
type VaultCustodyHandoffEntry struct {
	Reference string    `json:"reference"`
	SessionID string    `json:"session_id"`
	Value     []byte    `json:"value"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (h *VaultCustodyHandoff) Clear() {
	for i := range h.Entries {
		clear(h.Entries[i].Value)
	}
	h.Entries = nil
}

// Export hands every held record to the caller and wipes this daemon's copy: the successor holds
// the only one. Requests that raced the export see a stale generation and unlock again.
func (s *VaultCustodyStore) Export() (VaultCustodyHandoff, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := VaultCustodyHandoff{Operation: "import"}
	if s.closed {
		return out, ErrVaultCustodyStale
	}
	s.expireLocked(time.Now())
	for ref, e := range s.entries {
		if e.present {
			raw, err := json.Marshal(struct {
				Version int `json:"version"`
				config.PasswordVaultRecord
			}{1, e.record})
			if err != nil {
				out.Clear()
				return VaultCustodyHandoff{}, ErrVaultCustodyInvalid
			}
			out.Entries = append(out.Entries, VaultCustodyHandoffEntry{Reference: ref, SessionID: e.session, Value: raw, ExpiresAt: e.expires})
		}
		clearVaultCustodyRecord(&e.record)
		e.size, e.present = 0, false
		s.lockEntryLocked(e)
		delete(s.entries, ref)
	}
	s.scheduleLocked()
	return out, nil
}

// Import accepts a predecessor's export into a daemon that holds no record yet (a client may already
// have read the empty store); a held record means the handoff came late or twice and is refused whole.
func (s *VaultCustodyStore) Import(handoff VaultCustodyHandoff) error {
	if handoff.Operation != "import" || len(handoff.Entries) > vaultCustodyMaximumEntries {
		return ErrVaultCustodyInvalid
	}
	entries := make(map[string]*vaultCustodyEntry, len(handoff.Entries))
	discard := func() {
		for _, e := range entries {
			clearVaultCustodyRecord(&e.record)
		}
	}
	total := 0
	for _, in := range handoff.Entries {
		if !validVaultCustodyReference(in.Reference) || !validVaultCustodySession(in.SessionID) || entries[in.Reference] != nil {
			discard()
			return ErrVaultCustodyInvalid
		}
		record, err := validateVaultCustodyRecord(in.Reference, in.Value)
		if err != nil {
			discard()
			return ErrVaultCustodyInvalid
		}
		total += len(in.Value)
		var seed [8]byte
		if _, err := rand.Read(seed[:]); err != nil {
			clearVaultCustodyRecord(&record)
			discard()
			return ErrVaultCustodyInvalid
		}
		// A fresh generation: clients holding the old daemon's generation re-read before writing.
		generation := binary.BigEndian.Uint64(seed[:])&((1<<52)-1) | 1
		entries[in.Reference] = &vaultCustodyEntry{record: record, size: len(in.Value), present: true, generation: generation, session: in.SessionID, expires: in.ExpiresAt, changed: make(chan struct{})}
	}
	if total > vaultCustodyMaximumBytes {
		discard()
		return ErrVaultCustodyLimit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.closed
	for _, e := range s.entries {
		held = held || e.present
	}
	if held {
		discard()
		return ErrVaultCustodyStale
	}
	for _, e := range s.entries {
		s.invalidateLeaseLocked(e)
	}
	s.entries = entries
	s.expireLocked(time.Now())
	s.scheduleLocked()
	return nil
}
