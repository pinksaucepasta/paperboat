package admission

import (
	"maps"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

const (
	// keptMargin is the life an answer must still have to be used: a request can wait 5 s for a starting temporary tunnel before
	// its machine reads the answer, and the machine refuses an expired one.
	keptMargin  = 5 * time.Second
	maximumKept = 4096
)

// Kept holds positive access answers until just before they expire, so a busy script does not ask the server about each
// request. It never holds a refusal. When it is full of live answers, a new one is not kept. The zero value is ready.
type Kept[V any] struct {
	mu      sync.Mutex
	answers map[string]keptAnswer[V]
}

type keptAnswer[V any] struct {
	value   V
	expires time.Time
}

func (a keptAnswer[V]) usable() bool { return serverclock.Until(a.expires) > keptMargin }

func (k *Kept[V]) Get(key string) (V, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	answer, ok := k.answers[key]
	if !ok || !answer.usable() {
		var none V
		return none, false
	}
	return answer.value, true
}

func (k *Kept[V]) Put(key string, value V, expires time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.answers) >= maximumKept {
		maps.DeleteFunc(k.answers, func(_ string, answer keptAnswer[V]) bool { return !answer.usable() })
		if len(k.answers) >= maximumKept {
			return
		}
	}
	if k.answers == nil {
		k.answers = map[string]keptAnswer[V]{}
	}
	k.answers[key] = keptAnswer[V]{value, expires}
}

// DropWhere drops every answer gone says so of.
func (k *Kept[V]) DropWhere(gone func(V) bool) {
	k.mu.Lock()
	maps.DeleteFunc(k.answers, func(_ string, answer keptAnswer[V]) bool { return gone(answer.value) })
	k.mu.Unlock()
}

func (k *Kept[V]) Drop(key string) {
	k.mu.Lock()
	delete(k.answers, key)
	k.mu.Unlock()
}
