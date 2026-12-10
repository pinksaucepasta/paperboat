package errorreport

import (
	"os"
	"strconv"
	"sync"
)

// DefaultSuccessSampleEvery is the one place that says how many successful routine observations (daemon polls and
// other TransportOperation requests) share one exported log and trace: 1 in 10. PB_SENTRY_SUCCESS_SAMPLE_EVERY
// overrides it; 1 sends every one. Failed, rejected and canceled observations, exceptions and faults are never
// sampled, and the operation count and duration metrics stay complete.
// Prior art: cloudflared reports errors only (cmd/cloudflared/tunnel/cmd.go:328-331), Tailscale gates uploads by
// verbosity (logtail/logtail.go:379-382), Teleport samples traces by ratio (lib/observability/tracing/tracing.go:241).
const DefaultSuccessSampleEvery = 10

// successSampleEvery reads the override; ok is false for a value that is not a whole number of at least 1.
func successSampleEvery() (every uint64, ok bool) {
	raw := os.Getenv("PB_SENTRY_SUCCESS_SAMPLE_EVERY")
	if raw == "" {
		return DefaultSuccessSampleEvery, true
	}
	every, err := strconv.ParseUint(raw, 10, 64)
	return every, err == nil && every >= 1
}

// routineSampler decides, per component/operation, which successes are exported. A counter, not randomness, so the
// same sequence always samples the same observations. Keys are finite: Component and Operation allow-list them.
type routineSampler struct {
	mu    sync.Mutex
	every uint64
	ops   map[string]*routineState
}

type routineState struct {
	seen       uint64 // successes since the first, counting only those that were not a recovery
	recovering bool   // a non-success happened since the last exported success
}

// keep reports whether this observation's log and trace are exported. The first success after a failure always is,
// so the recovery of a polled operation is never sampled away.
func (s *routineSampler) keep(key, outcome string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ops == nil {
		s.ops = map[string]*routineState{}
	}
	state := s.ops[key]
	if state == nil {
		state = &routineState{}
		s.ops[key] = state
	}
	if outcome != "success" {
		state.recovering = true
		return true
	}
	if state.recovering {
		state.recovering = false
		return true
	}
	state.seen++
	return s.every <= 1 || (state.seen-1)%s.every == 0
}
