package store

import (
	"sort"
	"strings"
)

var names []string

func init() { names = append(names, strings.ToUpper("a")) }

// First is generic, which the tool must leave whole.
func First[T any](list []T) T { return list[0] }

type pair[T any] struct{ a, b T }

func (p pair[T]) swap() pair[T] { return pair[T]{p.b, p.a} }

func sortedNames() []string {
	sort.Strings(names)

	return names
}
