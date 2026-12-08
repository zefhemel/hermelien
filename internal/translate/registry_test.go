package translate

import (
	"slices"
	"testing"
)

// entry is a registry value whose ending the test sets.
type entry struct{ done bool }

func (e *entry) ended() bool { return e.done }

func keys(r *registry[int, *entry]) []int {
	var ks []int
	for k := range r.each {
		ks = append(ks, k)
	}
	return ks
}

// At its cap the registry evicts the entry that ended first, and never a live
// one (even one that ended, was remembered, and came back).
func TestRegistryEvictsOldestEnded(t *testing.T) {
	r := newRegistry[int, *entry](2)
	for k := range 6 {
		r.add(k, &entry{})
	}
	end := func(k int) {
		e, _ := r.get(k)
		e.done = true
		r.end(k)
	}
	end(3)
	end(1)
	if got := keys(r); !slices.Equal(got, []int{0, 1, 2, 3, 4, 5}) {
		t.Fatalf("under the cap: %v", got)
	}
	end(4) // 3 ended first: evicted
	if got := keys(r); !slices.Equal(got, []int{0, 1, 2, 4, 5}) {
		t.Fatalf("after the cap: %v", got)
	}
	if _, ok := r.get(3); ok {
		t.Error("evicted entry still found")
	}
	// 1 is remembered as ended but lives again: it is not evicted.
	e1, _ := r.get(1)
	e1.done = false
	end(5)
	if got := keys(r); !slices.Equal(got, []int{0, 1, 2, 4, 5}) {
		t.Fatalf("a live entry was evicted: %v", got)
	}
	if _, ok := r.live(1); !ok {
		t.Error("entry 1 is not live")
	}
	if _, ok := r.live(4); ok {
		t.Error("ended entry 4 is live")
	}
	// Ending a key twice, or one not held, changes nothing.
	end(5)
	r.end(99)
	if got := keys(r); !slices.Equal(got, []int{0, 1, 2, 4, 5}) {
		t.Fatalf("a repeated end evicted: %v", got)
	}
	// Live entries are never evicted, however many there are.
	for k := 10; k < 20; k++ {
		r.add(k, &entry{})
	}
	if r.len() != 15 {
		t.Errorf("len = %d, want 15", r.len())
	}
}

// The eviction hook sees each evicted entry.
func TestRegistryEvictedHook(t *testing.T) {
	r := newRegistry[int, *entry](1)
	var gone []int
	r.evicted = func(k int, _ *entry) { gone = append(gone, k) }
	for k := range 3 {
		r.add(k, &entry{done: true})
	}
	if !slices.Equal(gone, []int{0, 1}) || !slices.Equal(keys(r), []int{2}) {
		t.Errorf("evicted %v, kept %v", gone, keys(r))
	}
}
