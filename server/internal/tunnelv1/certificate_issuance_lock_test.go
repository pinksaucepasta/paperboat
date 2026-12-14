package tunnelv1

import (
	"context"
	"sync"
	"time"
)

// testMemoryIssuanceLock is this package's in-memory tunnelcert.IssuanceLock
// for coordinator tests that need a lock without a database (the deleted
// tunnelcert.NewMemoryLock, copied from tunnelcert's MemoryLock semantics:
// a higher generation fences older retries even after expiry).
type testMemoryIssuanceLock struct {
	mu     sync.Mutex
	leases map[string]testMemoryLease
}

type testMemoryLease struct {
	owner      string
	until      time.Time
	generation uint64
}

func newTestMemoryIssuanceLock() *testMemoryIssuanceLock {
	return &testMemoryIssuanceLock{leases: make(map[string]testMemoryLease)}
}

func (l *testMemoryIssuanceLock) Acquire(_ context.Context, domainID, owner string, generation uint64, now, until time.Time) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lease, ok := l.leases[domainID]
	if ok {
		if generation < lease.generation {
			return false, nil
		}
		if lease.until.After(now) && lease.owner != owner {
			return false, nil
		}
	}
	l.leases[domainID] = testMemoryLease{owner: owner, until: until, generation: generation}
	return true, nil
}

func (l *testMemoryIssuanceLock) Release(_ context.Context, domainID, owner string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lease, ok := l.leases[domainID]; ok && lease.owner == owner {
		delete(l.leases, domainID)
	}
	return nil
}

func (l *testMemoryIssuanceLock) ReleaseGeneration(_ context.Context, domainID, owner string, generation uint64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lease, ok := l.leases[domainID]; ok && lease.owner == owner && lease.generation == generation {
		delete(l.leases, domainID)
	}
	return nil
}
