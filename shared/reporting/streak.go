package reporting

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Streak bounds. A key quiet for streakQuiet starts a new streak: a path with no success signal (a visitor's request)
// still reports again after an outage that ended unseen. streakKeys bounds the keys remembered; once they are all in
// a streak, further keys share one overflow streak, so many failing keys at once still report once, not once per key.
// Within one streak, streakKinds bounds the kinds of failure recorded (further kinds share one overflow kind, recorded
// once) and streakExceptions the kinds sent as exceptions.
const (
	streakQuiet      = 10 * time.Minute
	streakKeys       = 256
	streakKinds      = 16
	streakExceptions = 4
	streakOverflow   = "\x00overflow"
)

// Streaks tells the first failure of each kind in a repeating failure (a loop's retries, a dependency every request
// needs) from its repeats, so the tracker gets one event per kind and streak, not one per attempt, and the streak's
// end one recovery grouped with the failure that was sent: Tailscale's per-format rate limit (types/logger/logger.go
// RateLimitedFnWithClock) and cloudflared's ignoredErrors keep a retry loop out of their logs and tracker the same
// way, and Tailscale's health Tracker.SetUnhealthy/SetHealthy raises a warnable once and clears it on recovery. It is
// the one owner of every streak's state. The zero value is ready.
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
	kinds       []string // kinds recorded in this streak
	raised      int      // kinds sent as exceptions
	first       any      // the failure the recovery is grouped with (StreakFailure.Keep)
	sent        bool     // first was sent as an event: its recovery is one too
}

// StreakFailure is what to do with one failure (Streaks.Fail).
type StreakFailure struct {
	Record bool // the streak's first failure of this kind: record it; the others are repeats
	Raise  bool // and send it as an exception
	owner  *Streaks
	streak *streak
}

// StreakEnd is a streak that Recover ended: Failures is 0 when the key was not failing.
type StreakEnd struct {
	Failures uint64
	Since    time.Time
	First    any  // the failure kept for the recovery (StreakFailure.Keep), nil when none was
	Sent     bool // First was sent as an event: the recovery is one too
}

// Fail counts one failure of key and returns what to do with it. It is recorded when it is the streak's first of
// kind, except that a streak whose first failure is expected (a cause the network makes, which the next attempt often
// clears) records nothing until its second. A recorded failure is raised when the caller would send it (raise) and
// the streak has sent fewer than streakExceptions.
func (s *Streaks) Fail(key, kind string, expected, raise bool) StreakFailure {
	return s.fail(key, kind, expected, raise, true)
}

// FailUntilRecovered is Fail for a loop that ends every streak by Recover: a quiet spell (a backoff longer than
// streakQuiet) does not start a new streak, so a loop retrying every 15 minutes still reports once. A Streaks is used
// with one of Fail and FailUntilRecovered, not both.
func (s *Streaks) FailUntilRecovered(key, kind string, raise bool) StreakFailure {
	return s.fail(key, kind, false, raise, false)
}

func (s *Streaks) fail(key, kind string, expected, raise, quiet bool) StreakFailure {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	if st := s.keys[key]; st != nil && quiet && now.Sub(st.last) >= streakQuiet {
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
	if expected && st.failures < 2 {
		return StreakFailure{}
	}
	if len(st.kinds) >= streakKinds && !slices.Contains(st.kinds, kind) {
		kind = streakOverflow
	}
	if slices.Contains(st.kinds, kind) {
		return StreakFailure{}
	}
	st.kinds = append(st.kinds, kind)
	raise = raise && st.raised < streakExceptions
	if raise {
		st.raised++
	}
	return StreakFailure{Record: true, Raise: raise, owner: s, streak: st}
}

// Keep holds failure as the one the streak's recovery is grouped with: its first recorded failure, replaced by its
// first sent one. A streak that ended meanwhile is not changed.
func (f StreakFailure) Keep(failure any, sent bool) {
	if f.streak == nil {
		return
	}
	f.owner.mu.Lock()
	defer f.owner.mu.Unlock()
	if f.streak.first == nil || sent && !f.streak.sent {
		f.streak.first, f.streak.sent = failure, sent
	}
}

// Failing reports whether any key is in a streak.
func (s *Streaks) Failing() bool { return s != nil && s.failing.Load() > 0 }

// Recover ends key's streak. Keys left quiet (a failure that stopped with no success to end it) are forgotten here,
// at most once per streakQuiet, so they do not keep every success path on the lock.
func (s *Streaks) Recover(key string) StreakEnd {
	if !s.Failing() {
		return StreakEnd{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	st := s.keys[key]
	if st == nil {
		if now.Sub(s.pruned) >= streakQuiet {
			s.prune(now)
		}
		return StreakEnd{}
	}
	s.drop(key)
	return StreakEnd{Failures: st.failures, Since: st.since, First: st.first, Sent: st.sent}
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
