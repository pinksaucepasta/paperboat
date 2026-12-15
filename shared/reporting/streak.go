package reporting

import (
	"sync"
	"sync/atomic"
	"time"
)

// Streak bounds. A key quiet for streakQuiet starts a new streak: a path with no success signal (a visitor's request)
// still reports again after an outage that ended unseen. streakKeys bounds the keys remembered; once they are all in
// a streak, further keys share one overflow streak, so many failing keys at once still report once, not once per key.
const (
	streakQuiet    = 10 * time.Minute
	streakKeys     = 256
	streakOverflow = "\x00overflow"
)

// Streaks tells the first failure of a repeating failure (a loop's retries, a dependency every request needs) from
// its repeats, so the tracker gets one event per streak, not one per attempt: Tailscale's per-format rate limit
// (types/logger/logger.go RateLimitedFnWithClock) and cloudflared's ignoredErrors keep a retry loop out of their logs
// and tracker the same way. The zero value is ready.
type Streaks struct {
	mu      sync.Mutex
	failing atomic.Int32 // keys in a streak: Recover on a success path is one atomic load when nothing fails
	keys    map[string]*streak
	pruned  time.Time
	now     func() time.Time
}

type streak struct {
	failures    uint64
	since, last time.Time
	reported    bool
}

// Fail counts one failure of key and reports whether it is the streak's report: its first failure, or, while every
// failure so far was expected (a cause the network makes, which the next attempt often clears), its second.
func (s *Streaks) Fail(key string, expected bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	if st := s.keys[key]; st != nil && now.Sub(st.last) >= streakQuiet {
		s.drop(key)
	}
	st := s.keys[key]
	if st == nil {
		if s.keys == nil {
			s.keys = make(map[string]*streak)
		}
		if len(s.keys) >= streakKeys {
			s.prune(now)
		}
		if len(s.keys) >= streakKeys {
			key = streakOverflow
			st = s.keys[key]
		}
	}
	if st == nil {
		st = &streak{since: now}
		s.keys[key] = st
		s.failing.Add(1)
	}
	st.failures++
	st.last = now
	if st.reported || expected && st.failures < 2 {
		return false
	}
	st.reported = true
	return true
}

// Failing reports whether any key is in a streak.
func (s *Streaks) Failing() bool { return s != nil && s.failing.Load() > 0 }

// Recover ends key's streak and returns how many failures it held and when it began; failures is 0 when key was not
// failing. Keys left quiet (a failure that stopped with no success to end it) are forgotten here, at most once per
// streakQuiet, so they do not keep every success path on the lock.
func (s *Streaks) Recover(key string) (failures uint64, since time.Time) {
	if !s.Failing() {
		return 0, time.Time{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	st := s.keys[key]
	if st == nil {
		if now.Sub(s.pruned) >= streakQuiet {
			s.prune(now)
		}
		return 0, time.Time{}
	}
	s.drop(key)
	return st.failures, st.since
}

// prune forgets keys quiet for streakQuiet; s.mu is held.
func (s *Streaks) prune(now time.Time) {
	s.pruned = now
	for k, st := range s.keys {
		if now.Sub(st.last) >= streakQuiet {
			s.drop(k)
		}
	}
}

func (s *Streaks) drop(key string) {
	delete(s.keys, key)
	s.failing.Add(-1)
}

func (s *Streaks) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}
