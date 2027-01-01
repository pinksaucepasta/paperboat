package reporting

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// FloodStateFile is the name of a flood guard's state file in a binary's durable state directory.
const FloodStateFile = "sentry-flood.json"

// Flood limits. The error tracker's quota is small and shared by the whole fleet, and a crash loop starts a
// new process each time, so no per-process counter fills. One process, or all sharing a state file, sends
// at most floodHourlyEvents error events an hour, split into two allowances that never borrow: explicit
// failure reports (Admit) and log events (AdmitLog). Each is a token bucket holding half of it and refilling
// the other half over an hour.
const (
	floodHourlyEvents    = 30 // errors of every kind in any hour:
	logHourlyEvents      = 10 // the log bridge's events,
	explicitHourlyEvents = floodHourlyEvents - logHourlyEvents

	floodBurst   = 3                        // one key is sent this many times at once, then:
	faultPerHour = 1                        // an explicit fault once an hour,
	logPerHour   = 6                        // a log call site once in 10 minutes
	floodBudget  = explicitHourlyEvents / 2 // distinct faults at once
	// LogEventBurst is the most log events that can pass at once.
	LogEventBurst = logHourlyEvents / 2
	floodKeys     = 64       // distinct keys remembered per allowance; the least recently used is forgotten first
	floodMaxLen   = 64 << 10 // a state file larger than this is ignored
)

// FloodGuard decides whether an error event may be sent: a token bucket per key (a fault, or the file and
// line of a log call) in a bounded LRU, a count of what was held back, added as a tag to the next event that
// passes, and one bucket over all keys as the hourly cap. With a state file the buckets survive a restart,
// which is what stops a crash loop; without one they live for the process.
type FloodGuard struct {
	mu     sync.Mutex
	path   string
	now    func() time.Time
	limits floodLimits
	state  floodState
	held   atomic.Uint64
}

// Suppressed counts the events this guard held back in this process.
func (g *FloodGuard) Suppressed() uint64 {
	if g == nil {
		return 0
	}
	return g.held.Load()
}

// floodLimits are one guard's two token buckets: burst and perHour for each key, budget and budgetPerHour for all
// keys together. keys bounds the buckets remembered.
type floodLimits struct {
	burst, perHour, budget, budgetPerHour float64
	keys                                  int
}

type floodBucket struct {
	Tokens     float64 `json:"tokens"`
	At         int64   `json:"at"` // unix seconds of the last refill
	Suppressed uint32  `json:"suppressed,omitempty"`
}

type floodState struct {
	Budget floodBucket             `json:"budget"`
	Keys   map[string]*floodBucket `json:"keys"`
	// The log bridge's own allowance (AdmitLog), in the same file so it survives a restart too.
	LogBudget floodBucket             `json:"log_budget"`
	LogKeys   map[string]*floodBucket `json:"log_keys,omitempty"`
}

// NewFloodGuard returns a guard; path "" keeps the state in memory only.
func NewFloodGuard(path string) *FloodGuard {
	return &FloodGuard{path: path, now: time.Now, limits: floodLimits{floodBurst, faultPerHour, floodBudget, floodBudget, floodKeys}}
}

// SetPath makes the guard persist its state in path ("" stops persisting).
func (g *FloodGuard) SetPath(path string) {
	g.mu.Lock()
	g.path = path
	g.mu.Unlock()
}

// Admit reports whether the event for key may be sent and, when it may, how many events for that key were held
// back since the last one that was sent.
func (g *FloodGuard) Admit(key string) (ok bool, suppressed uint32) {
	return g.admit(key, false, 0)
}

// AdmitLog is Admit for a log event, from the log bridge's allowance, which it shares with no explicit report. held
// counts records an earlier stage already held back before this one; they join the key's count, so the number
// reported with the next event that passes includes them.
func (g *FloodGuard) AdmitLog(key string, held uint64) (ok bool, suppressed uint32) {
	return g.admit(key, true, held)
}

func (g *FloodGuard) admit(key string, logs bool, held uint64) (ok bool, suppressed uint32) {
	if g == nil {
		return true, saturate(held)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now().Unix()
	g.load()
	limits, keys, budget := g.limits, &g.state.Keys, &g.state.Budget
	if logs {
		limits.perHour, limits.budget, limits.budgetPerHour = logPerHour, LogEventBurst, LogEventBurst
		keys, budget = &g.state.LogKeys, &g.state.LogBudget
	}
	if *keys == nil {
		*keys = map[string]*floodBucket{}
	}
	bucket := (*keys)[key]
	if bucket == nil {
		bucket = &floodBucket{Tokens: limits.burst, At: now}
		evict(*keys, limits.keys)
		(*keys)[key] = bucket
	}
	refill(bucket, now, limits.burst, limits.perHour)
	if budget.At == 0 {
		*budget = floodBucket{Tokens: limits.budget, At: now}
	}
	refill(budget, now, limits.budget, limits.budgetPerHour)
	defer g.save()
	if bucket.Tokens < 1 || budget.Tokens < 1 {
		bucket.Suppressed = saturate(uint64(bucket.Suppressed) + uint64(saturate(held)) + 1)
		g.held.Add(1)
		return false, 0
	}
	bucket.Tokens--
	budget.Tokens--
	suppressed, bucket.Suppressed = saturate(uint64(bucket.Suppressed)+uint64(saturate(held))), 0
	return true, suppressed
}

func saturate(count uint64) uint32 { return uint32(min(count, math.MaxUint32)) }

// refill adds perHour tokens an hour, up to capacity. A clock that moved backwards adds nothing.
func refill(b *floodBucket, now int64, capacity, perHour float64) {
	b.Tokens = min(capacity, b.Tokens+float64(max(now-b.At, 0))*perHour/3600)
	b.At = max(b.At, now)
}

// evict makes room for one more key under bound.
func evict(keys map[string]*floodBucket, bound int) {
	for len(keys) >= bound {
		oldestKey, oldest := "", int64(math.MaxInt64)
		for key, bucket := range keys {
			if bucket.At < oldest {
				oldestKey, oldest = key, bucket.At
			}
		}
		delete(keys, oldestKey)
	}
}

// load replaces the state with the file's, so concurrent processes of one machine share it. A missing, oversized
// or unreadable file leaves the in-memory state in place.
func (g *FloodGuard) load() {
	if g.path == "" {
		return
	}
	file, err := os.Open(g.path)
	if err != nil {
		return
	}
	defer file.Close()
	var state floodState
	if json.NewDecoder(io.LimitReader(file, floodMaxLen)).Decode(&state) != nil || len(state.Keys) > g.limits.keys || len(state.LogKeys) > g.limits.keys {
		return
	}
	for _, keys := range []map[string]*floodBucket{state.Keys, state.LogKeys} {
		for _, bucket := range keys {
			if bucket == nil || math.IsNaN(bucket.Tokens) || math.IsNaN(state.Budget.Tokens) || math.IsNaN(state.LogBudget.Tokens) {
				return
			}
		}
	}
	g.state = state
}

// save writes the state best effort: a flood guard must never be the reason a failure is lost or a process stops.
func (g *FloodGuard) save() {
	if g.path == "" {
		return
	}
	data, err := json.Marshal(g.state)
	if err != nil {
		return
	}
	temp, err := os.CreateTemp(filepath.Dir(g.path), ".sentry-flood-*")
	if err != nil {
		return
	}
	_, werr := temp.Write(data)
	if cerr := temp.Close(); werr != nil || cerr != nil || os.Rename(temp.Name(), g.path) != nil {
		_ = os.Remove(temp.Name())
	}
}
