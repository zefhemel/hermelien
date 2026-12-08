package hermes

import (
	"slices"
	"sync"
)

// boundedMap is a map that holds at most max entries, evicting the oldest
// insertion first (an update keeps an entry's place). It is safe for
// concurrent use.
type boundedMap[K comparable, V any] struct {
	mu    sync.Mutex
	max   int
	m     map[K]V
	order []K // insertion order, oldest first
}

func newBoundedMap[K comparable, V any](max int) *boundedMap[K, V] {
	return &boundedMap[K, V]{max: max, m: map[K]V{}}
}

// Get is k's value, and whether k is present.
func (b *boundedMap[K, V]) Get(k K) (V, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.m[k]
	return v, ok
}

// Put sets k to v, evicting the oldest entry when a new k would exceed max.
func (b *boundedMap[K, V]) Put(k K, v V) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.m[k]; !ok {
		if len(b.order) >= b.max {
			delete(b.m, b.order[0])
			b.order = slices.Delete(b.order, 0, 1)
		}
		b.order = append(b.order, k)
	}
	b.m[k] = v
}

// Delete removes k (if present).
func (b *boundedMap[K, V]) Delete(k K) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.m[k]; !ok {
		return
	}
	delete(b.m, k)
	if i := slices.Index(b.order, k); i >= 0 {
		b.order = slices.Delete(b.order, i, i+1)
	}
}
