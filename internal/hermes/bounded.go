package hermes

import (
	"sync"

	"hermelien/internal/bounded"
)

// boundedMap is a map that holds at most max entries, evicting the oldest
// insertion first (an update keeps an entry's place). It is safe for
// concurrent use.
type boundedMap[K comparable, V any] struct {
	mu sync.Mutex
	f  *bounded.FIFO[K, V]
}

func newBoundedMap[K comparable, V any](max int) *boundedMap[K, V] {
	return &boundedMap[K, V]{f: bounded.New[K, V](max)}
}

// Get is k's value, and whether k is present.
func (b *boundedMap[K, V]) Get(k K) (V, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.f.Get(k)
}

// Put sets k to v, evicting the oldest entry when a new k would exceed max.
func (b *boundedMap[K, V]) Put(k K, v V) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.f.Update(k, v) {
		b.f.Put(k, v)
	}
}

// Delete removes k (if present).
func (b *boundedMap[K, V]) Delete(k K) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.f.Delete(k)
}
