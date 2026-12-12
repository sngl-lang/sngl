// Package records is a Go package for golden fixtures to import with `go:`:
// android's bridge holds its structs as immutable records, so a write to one
// rebuilds it (testdata/android_go_bridge_writes.txtar).
package records

// Todo is a record a program keeps as state, in a list, and in a local.
type Todo struct {
	Text string
	Done bool
	Tags []string
}

// Box holds a record in a field and a list of them, so a write reaches one
// along a path.
type Box struct {
	Top   Todo
	Items []Todo
}

// Load returns no todos; its result is the list a program writes into.
func Load() []Todo { return nil }
