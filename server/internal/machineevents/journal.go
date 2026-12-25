package machineevents

import (
	"strings"
	"sync"
	"time"
)

// Journal collects the notifications under one prefix for a reader that comes by from time to time and keeps what it read:
// it then reads again only what they name. It is only as good as the notifications (see Cache): while the hub is not
// listening, and once after every change of that, the reader is told to read everything.
type Journal struct {
	hub       *Hub
	prefix    string
	mu        sync.Mutex
	listening bool
	lost      bool
	names     map[string]struct{}
}

// journalLimit bounds what a journal nobody reads holds; past it the reader reads everything.
const journalLimit = 4096

// NewJournal returns a journal of the notifications "prefix<name>"; "prefix" alone means everything changed. Close it.
func (h *Hub) NewJournal(prefix string) *Journal {
	j := &Journal{hub: h, prefix: prefix, lost: true, names: map[string]struct{}{}}
	h.mu.Lock()
	defer h.mu.Unlock()
	j.listening = h.attached
	h.caches = append(h.caches, j)
	return j
}

// Take returns the names notified since the last Take, and whether they are all that changed. Call it before reading.
func (j *Journal) Take() (names []string, complete bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	complete = j.listening && !j.lost
	for name := range j.names {
		names = append(names, name)
	}
	clear(j.names)
	j.lost = false
	return names, complete
}

// Lose makes the next Take say that everything may have changed: the reader failed with what the last one named.
func (j *Journal) Lose() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.lost = true
	clear(j.names)
}

// Close ends the journal.
func (j *Journal) Close() {
	j.hub.mu.Lock()
	defer j.hub.mu.Unlock()
	for i, c := range j.hub.caches {
		if c == invalidated(j) {
			j.hub.caches = append(j.hub.caches[:i:i], j.hub.caches[i+1:]...)
			return
		}
	}
}

func (j *Journal) drop(key string) {
	name, ok := strings.CutPrefix(key, j.prefix)
	if !ok {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if name == "" || len(j.names) >= journalLimit {
		j.lost = true
		clear(j.names)
	}
	if !j.lost {
		j.names[name] = struct{}{}
	}
}

func (j *Journal) reset(listening bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.listening, j.lost = listening, true
	clear(j.names)
}

func (j *Journal) expire(time.Time) {}
