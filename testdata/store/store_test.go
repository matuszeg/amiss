package store

import (
	"errors"
	"testing"
)

func TestUse(t *testing.T) {
	s := Open()
	if err := s.Set("a", "b"); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get("a"); err != nil || v != "b" {
		t.Fatal(v, err)
	}
	if ok, err := s.Has("a"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if s.Size() != 1 {
		t.Fatal("size")
	}
	if err := s.Delete("a"); err != nil {
		t.Fatal(err)
	}
}

func TestClosed(t *testing.T) {
	s := Open()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("a", "b"); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if _, err := s.Get("a"); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if s.Len() != 0 {
		t.Fatal("len")
	}
}
