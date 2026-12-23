package store

import "testing"

func TestRing(t *testing.T) {
	r := &Ring{vals: []*int{new(int)}}
	if err := r.A(); err != nil {
		t.Fatal(err)
	}
	if err := (&Ring{off: true}).A(); err == nil {
		t.Fatal("off")
	}
	if err := (&Ring{n: -1}).A(); err == nil {
		t.Fatal("negative")
	}
}
