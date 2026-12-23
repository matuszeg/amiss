package store

// Sum lacks both checks, in a file that imports neither errors nor fmt.
func (r *Ring) Sum() (int, error) {
	return *r.vals[0], nil
}
