package bounded

import (
	"fmt"
	"testing"
)

func TestPutDropsOldestAndRefreshesAge(t *testing.T) {
	f := New[string, int](3)
	for i := range 3 {
		f.Put(fmt.Sprint(i), i)
	}
	f.Put("0", 10) // now the newest
	f.Put("3", 3)  // drops "1"
	if _, ok := f.Get("1"); ok {
		t.Error(`"1" survived past capacity`)
	}
	if v, ok := f.Get("0"); !ok || v != 10 {
		t.Errorf(`Get("0") = %d, %v; want 10, true`, v, ok)
	}
	if f.Len() != 3 {
		t.Errorf("Len = %d, want 3", f.Len())
	}
}

func TestUpdateKeepsAge(t *testing.T) {
	f := New[string, int](2)
	f.Put("a", 1)
	f.Put("b", 2)
	if !f.Update("a", 10) || f.Update("missing", 0) {
		t.Fatal("Update must report presence")
	}
	f.Put("c", 3) // drops "a", still the oldest
	if _, ok := f.Get("a"); ok {
		t.Error(`"a" survived; Update must not refresh its age`)
	}
}

func TestDeleteRemovesFromOrder(t *testing.T) {
	f := New[string, bool](2)
	f.Put("a", true)
	f.Delete("a")
	f.Put("a", true)
	f.Put("b", true)
	if _, ok := f.Get("a"); !ok {
		t.Error(`re-put "a" dropped by its deleted earlier self`)
	}
}
