package hermes

import (
	"fmt"
	"testing"
)

func TestBoundedMapEvictsOldestFirst(t *testing.T) {
	m := newBoundedMap[string, int](3)
	for i := range 3 {
		m.Put(fmt.Sprint(i), i)
	}
	m.Put("1", 10) // an update keeps its place
	m.Put("3", 3)  // evicts "0"
	if _, ok := m.Get("0"); ok {
		t.Error(`"0" survived past capacity`)
	}
	for k, want := range map[string]int{"1": 10, "2": 2, "3": 3} {
		if got, ok := m.Get(k); !ok || got != want {
			t.Errorf("Get(%q) = %d, %v; want %d", k, got, ok, want)
		}
	}
	m.Put("4", 4) // evicts "1"
	if _, ok := m.Get("1"); ok {
		t.Error(`"1" survived; an update must not refresh its age`)
	}
}

func TestBoundedMapDelete(t *testing.T) {
	m := newBoundedMap[string, bool](2)
	m.Put("a", true)
	m.Put("b", true)
	m.Delete("a")
	m.Delete("missing")
	if _, ok := m.Get("a"); ok {
		t.Fatal(`"a" still there after Delete`)
	}
	m.Put("a", true) // room again: nothing evicted
	if _, ok := m.Get("b"); !ok {
		t.Error(`"b" evicted although a Delete made room`)
	}
	m.Put("c", true) // evicts "b", the oldest; the re-put "a" is newer
	if _, ok := m.Get("b"); ok {
		t.Error(`"b" survived past capacity`)
	}
	if _, ok := m.Get("a"); !ok {
		t.Error(`re-put "a" evicted by its deleted earlier self`)
	}
}
