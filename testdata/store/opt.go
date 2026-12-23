package store

type Opt struct{ n int }

func (o *Opt) One() int {
	if nil == o {
		return 0
	}

	return o.n
}

func (o *Opt) Two() int {
	if nil == o {
		return 0
	}

	return 2 * o.n
}

// Three crashes on a nil Opt.
func (o *Opt) Three() int { return 3 * o.n }
