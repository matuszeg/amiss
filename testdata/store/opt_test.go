package store

import "testing"

func TestOpt(t *testing.T) {
	var o *Opt
	if o.One() != 0 || (&Opt{n: 1}).One() != 1 {
		t.Fatal("one")
	}
}
