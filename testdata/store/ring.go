package store

import (
	"errors"
	"fmt"
)

type Ring struct {
	off  bool
	n    int
	vals []*int
}

func (r *Ring) A() error {
	if r.off {
		return errors.New("off")
	}
	if r.n < 0 {
		return fmt.Errorf("n is %d", r.n)
	}

	return r.add(1)
}

func (r *Ring) B() error {
	if r.off {
		return errors.New("off")
	}
	if r.n < 0 {
		return fmt.Errorf("n is %d", r.n)
	}

	return r.add(2)
}

func (r *Ring) add(n int) error {
	*r.vals[0] += n

	return nil
}
