package translate

import "slices"

// registry holds the turns, inputs, prompts or tasks the translator follows,
// by key, in the order they were added. Live entries are kept; ended ones are
// remembered (so a re-delivered event does not bring one back) up to a cap,
// beyond which the one that ended first is forgotten.
type registry[K comparable, V interface{ ended() bool }] struct {
	byKey map[K]V
	order []K // every entry, oldest first
	ring  []K // ended entries, in the order they ended
	keep  int // how many ended entries are remembered

	// evicted, if set, is called for each forgotten entry.
	evicted func(K, V)
}

func newRegistry[K comparable, V interface{ ended() bool }](keep int) *registry[K, V] {
	return &registry[K, V]{byKey: map[K]V{}, keep: keep}
}

// get is the entry k, live or ended.
func (r *registry[K, V]) get(k K) (V, bool) {
	v, ok := r.byKey[k]
	return v, ok
}

// live is the entry k if it has not ended.
func (r *registry[K, V]) live(k K) (V, bool) {
	v, ok := r.byKey[k]
	if !ok || v.ended() {
		var zero V
		return zero, false
	}
	return v, true
}

// add follows v as k. One added already ended counts as ended now.
func (r *registry[K, V]) add(k K, v V) {
	if _, ok := r.byKey[k]; !ok {
		r.order = append(r.order, k)
	}
	r.byKey[k] = v
	if v.ended() {
		r.end(k)
	}
}

// end records that the entry k ended, forgetting the entry that ended first
// once more than keep are remembered. An entry that lives again by then is
// not forgotten. Unknown keys and repeated ends change nothing.
func (r *registry[K, V]) end(k K) {
	if _, ok := r.byKey[k]; !ok || slices.Contains(r.ring, k) {
		return
	}
	r.ring = append(r.ring, k)
	for len(r.ring) > r.keep {
		old := r.ring[0]
		r.ring = r.ring[1:]
		v := r.byKey[old]
		if !v.ended() {
			continue
		}
		delete(r.byKey, old)
		if i := slices.Index(r.order, old); i >= 0 {
			r.order = slices.Delete(r.order, i, i+1)
		}
		if r.evicted != nil {
			r.evicted(old, v)
		}
	}
}

// forget stops following k, live or ended, as if it was never added.
func (r *registry[K, V]) forget(k K) {
	if _, ok := r.byKey[k]; !ok {
		return
	}
	delete(r.byKey, k)
	if i := slices.Index(r.order, k); i >= 0 {
		r.order = slices.Delete(r.order, i, i+1)
	}
	if i := slices.Index(r.ring, k); i >= 0 {
		r.ring = slices.Delete(r.ring, i, i+1)
	}
}

// each yields the entries oldest first (range over it). The registry may
// change while it runs.
func (r *registry[K, V]) each(yield func(K, V) bool) {
	for _, k := range slices.Clone(r.order) {
		v, ok := r.byKey[k]
		if ok && !yield(k, v) {
			return
		}
	}
}

// len is how many entries are followed, live and ended.
func (r *registry[K, V]) len() int { return len(r.byKey) }
