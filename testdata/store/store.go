// Package store has one function for each way a check can be absent.
package store

import (
	"errors"
	"io"
	"os"
	"sync"
)

var ErrClosed = errors.New("store closed")

type Store struct {
	mu     sync.Mutex
	closed bool
	data   map[string]string
	size   *int
	done   chan struct{}
	hold   chan struct{}
}

func Open() *Store {
	return &Store{data: map[string]string{}, size: new(int), done: make(chan struct{}), hold: make(chan struct{}, 1)}
}

func (s *Store) Get(k string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", ErrClosed
	}

	return s.data[k], nil
}

func (s *Store) Set(k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	s.data[k] = v
	*s.size++

	return nil
}

func (s *Store) Delete(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	delete(s.data, k)

	return nil
}

func (s *Store) Keys() ([]string, error) {
	if s.closed {
		return nil, ErrClosed
	}
	var ks []string
	for k := range s.data {
		ks = append(ks, k)
	}

	return ks, nil
}

func (s *Store) Has(k string) (bool, error) {
	if s.closed {
		return false, ErrClosed
	}
	_, ok := s.data[k]

	return ok, nil
}

func (s *Store) Range(f func(k, v string)) error {
	if s.closed {
		return ErrClosed
	}
	for k, v := range s.data {
		f(k, v)
	}

	return nil
}

func (s *Store) Clear() error {
	if s.closed {
		return ErrClosed
	}
	clear(s.data)

	return nil
}

func (s *Store) Swap(k, v string) (string, error) {
	if s.closed {
		return "", ErrClosed
	}
	old := s.data[k]
	s.data[k] = v

	return old, nil
}

// Size crashes on a closed store.
func (s *Store) Size() int {
	_ = s.data

	return *s.size
}

// Close crashes the second time.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.done)
	s.data, s.size = nil, nil
	s.closed = true

	return nil
}

// Wait hangs on a closed store.
func (s *Store) Wait() {
	_ = s.data
	if s.size == nil {
		<-s.hold
	}
}

// Count only crashes because Size does.
func (s *Store) Count() int {
	_ = s.data

	return s.Size() + 1
}

// Flush unlocks twice on a closed store, which nothing can recover from.
func (s *Store) Flush() {
	s.mu.Lock()
	if s.data == nil {
		s.mu.Unlock()
	}
	s.mu.Unlock()
}

// Info hands out a value that crashes when used.
func (s *Store) Info() (Info, error) { return info{s.size, s.data}, nil }

// Info describes a store.
type Info interface{ Size() int }

type info struct {
	size *int
	data map[string]string
}

func (i info) Size() int { return *i.size }

// Len works on a closed store, and a test says so.
func (s *Store) Len() int { return len(s.data) }

// Save quietly writes nothing on a closed store.
func (s *Store) Save(w io.Writer) error {
	for k, v := range s.data {
		if _, err := io.WriteString(w, k+"="+v+"\n"); err != nil {
			return err
		}
	}

	return nil
}

// Check reports the state by itself.
func (s *Store) Check() error {
	if s.data == nil {
		return errors.New("no data")
	}

	return nil
}

// Must panics on purpose.
func (s *Store) Must() {
	if s.data == nil {
		panic("store: used after Close")
	}
}

// First leaves the check to Keys.
func (s *Store) First() (string, error) {
	ks, err := s.Keys()
	if err != nil || len(ks) == 0 {
		return "", err
	}

	return ks[0], nil
}

// Reopen sets the state the others check.
func (s *Store) Reopen() {
	s.data, s.size, s.done = map[string]string{}, new(int), make(chan struct{})
	s.closed = false
}

// peek crashes on a closed store; only this package can call it.
func (s *Store) peek() int {
	_ = s.data

	return *s.size - 0
}

// Double calls peek without checking.
func (s *Store) Double() int { return 2 * s.peek() }

// Remove would crash on a closed store, but could delete a file on the way.
func (s *Store) Remove(name string) error {
	_ = s.data
	if *s.size > 0 {
		return os.Remove(name)
	}

	return nil
}
