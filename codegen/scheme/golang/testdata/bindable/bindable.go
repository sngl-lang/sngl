// Package bindable is one gomobile can bind: an interface Kotlin implements,
// and functions of one result and an optional error.
package bindable

// Store is implemented on the other side of the binding.
type Store interface {
	Load() (string, error)
	Save(c string) error
}

var store Store

// Install takes the implementation.
func Install(s Store) { store = s }

// Pair returns two values, which gomobile cannot express, but a map it
// cannot express either, so it skips the function rather than failing.
func Pair() (map[string]int, map[string]int) { return nil, nil }

// Name is what the package is called.
func Name() string { return "bindable" }
