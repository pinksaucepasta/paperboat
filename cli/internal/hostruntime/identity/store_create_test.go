package identity

import (
	"crypto/rand"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// barrierRandom holds every key generation until `want` of them are waiting (or a short limit passes), so openers
// that all found no key generate theirs at the same moment, as pairing and the host child's parts do on a fresh machine.
type barrierRandom struct {
	mu      sync.Mutex
	arrived int
	want    int
	all     chan struct{}
}

func (b *barrierRandom) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.arrived++; b.arrived == b.want {
		close(b.all)
	}
	b.mu.Unlock()
	select {
	case <-b.all:
	case <-time.After(300 * time.Millisecond):
	}
	return rand.Read(p)
}

func TestConcurrentOpensOfAFreshStoreShareOneKey(t *testing.T) {
	root := filepath.Join(t.TempDir(), "identity")
	const openers = 8
	random := &barrierRandom{want: openers, all: make(chan struct{})}
	keys := make([]string, openers)
	errs := make([]error, openers)
	var wg sync.WaitGroup
	for i := range openers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store, err := Open(Config{StateRoot: root, Random: random})
			if err == nil {
				keys[i] = store.Current().ID
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	disk, err := Open(Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	for i := range openers {
		if errs[i] != nil {
			t.Fatalf("opener %d: %v", i, errs[i])
		}
		if keys[i] != disk.Current().ID {
			t.Fatalf("opener %d holds key %s, the store keeps %s: a registration made with it fails every later load", i, keys[i], disk.Current().ID)
		}
	}
}
