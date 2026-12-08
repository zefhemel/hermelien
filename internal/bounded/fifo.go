// Package bounded holds a size-bounded map that forgets its oldest entries.
package bounded

import "container/list"

// FIFO is a map that keeps at most max entries, dropping the oldest first.
// Put makes an entry the newest; Update changes a value in place. Not safe
// for concurrent use.
type FIFO[K comparable, V any] struct {
	max   int
	byKey map[K]*list.Element
	order *list.List // of entry, oldest first
}

type entry[K comparable, V any] struct {
	key K
	val V
}

// New is an empty FIFO that holds at most max entries.
func New[K comparable, V any](max int) *FIFO[K, V] {
	return &FIFO[K, V]{max: max, byKey: map[K]*list.Element{}, order: list.New()}
}

// Get is k's value, and whether k is present.
func (f *FIFO[K, V]) Get(k K) (V, bool) {
	if e, ok := f.byKey[k]; ok {
		return e.Value.(entry[K, V]).val, true
	}
	var zero V
	return zero, false
}

// Put sets k to v, making it the newest entry, and drops the oldest entries
// past max.
func (f *FIFO[K, V]) Put(k K, v V) {
	if e, ok := f.byKey[k]; ok {
		e.Value = entry[K, V]{k, v}
		f.order.MoveToBack(e)
		return
	}
	f.byKey[k] = f.order.PushBack(entry[K, V]{k, v})
	for f.order.Len() > f.max {
		oldest := f.order.Front()
		delete(f.byKey, oldest.Value.(entry[K, V]).key)
		f.order.Remove(oldest)
	}
}

// Update sets an existing k to v without changing its age, and reports
// whether k was present.
func (f *FIFO[K, V]) Update(k K, v V) bool {
	e, ok := f.byKey[k]
	if ok {
		e.Value = entry[K, V]{k, v}
	}
	return ok
}

// Delete removes k (if present), from the order too.
func (f *FIFO[K, V]) Delete(k K) {
	if e, ok := f.byKey[k]; ok {
		f.order.Remove(e)
		delete(f.byKey, k)
	}
}

// Len is the number of entries.
func (f *FIFO[K, V]) Len() int { return len(f.byKey) }
