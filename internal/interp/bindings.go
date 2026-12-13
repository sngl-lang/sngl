package interp

import (
	"maps"

	"duckfam.us/sngl/ir"
)

// bindings is what one scope binds, written so that a Snapshot costs what the
// scope wrote since its last one rather than everything it holds.
//
// A snapshot reads as a copy: a write on either side after it is taken is not
// seen by the other. Made as a copy, each call of a function returning a
// value and each call of a lambda copied every binding of the scope it ran
// in -- every const, function and var of the package, for a call of two
// arguments -- which was two fifths of what the script suite allocated
// (design/performance.md). So what a scope held when it was snapshotted is
// frozen into a layer both sides read and neither writes, and each side
// writes a map of its own over it.
//
// Every read and write of a scope's bindings goes through the methods here:
// a layer's map is shared, and a write to one would be seen by every scope
// that holds it.
type bindings struct {
	// own is what this scope wrote since it was last shared, nil until it
	// writes: the only map it may write.
	own map[ir.Symbol]any
	// base is what it held then, newest layer first.
	base *layer
}

// layer is one frozen map of a chain, shadowing the ones under it.
type layer struct {
	m    map[ir.Symbol]any
	next *layer
}

// unbound is the value of a binding removed over a layer that still holds
// it: `delete` cannot reach into a map another scope reads.
type unbound struct{ _ byte }

var gone any = &unbound{}

func isGone(v any) bool {
	_, ok := v.(*unbound)
	return ok
}

func (l *layer) get(sym ir.Symbol) (any, bool) {
	for ; l != nil; l = l.next {
		if v, ok := l.m[sym]; ok {
			if isGone(v) {
				return nil, false
			}
			return v, true
		}
	}
	return nil, false
}

// get is sym's value and whether the scope binds it.
func (b *bindings) get(sym ir.Symbol) (any, bool) {
	if v, ok := b.own[sym]; ok {
		if isGone(v) {
			return nil, false
		}
		return v, true
	}
	if b.base == nil {
		return nil, false
	}
	return b.base.get(sym)
}

// at is sym's value, nil where the scope does not bind it.
func (b *bindings) at(sym ir.Symbol) any {
	v, _ := b.get(sym)
	return v
}

func (b *bindings) has(sym ir.Symbol) bool {
	_, ok := b.get(sym)
	return ok
}

func (b *bindings) set(sym ir.Symbol, v any) {
	if b.own == nil {
		b.own = map[ir.Symbol]any{}
	}
	b.own[sym] = v
}

// del unbinds sym.
func (b *bindings) del(sym ir.Symbol) {
	if b.base != nil {
		if _, ok := b.base.get(sym); ok {
			b.set(sym, gone)
			return
		}
	}
	delete(b.own, sym)
}

// share freezes what the scope has written and returns everything it binds,
// for a snapshot to read and write over. The scope writes a new map from
// here on.
//
// A layer no larger than twice the one going on top of it is merged into it,
// so the layers of a chain more than double going down and a read probes a
// number of maps logarithmic in what the scope binds, whatever the number of
// snapshots taken of it: a loop writing one counter and calling a function
// each turn keeps one small layer over the package's, not one per turn.
func (b *bindings) share() *layer {
	if len(b.own) == 0 {
		return b.base
	}
	m, next := b.own, b.base
	for next != nil && len(next.m) <= 2*len(m) {
		merged := make(map[ir.Symbol]any, len(m)+len(next.m))
		maps.Copy(merged, next.m)
		maps.Copy(merged, m)
		m, next = merged, next.next
	}
	if next == nil {
		// Nothing is left under it to shadow. m is the scope's own map or a
		// merge made above, which nothing else holds yet.
		for sym, v := range m {
			if isGone(v) {
				delete(m, sym)
			}
		}
	}
	b.base, b.own = &layer{m: m, next: next}, nil
	return b.base
}

// snapshot is a copy of b that costs nothing until one of the two writes.
func (b *bindings) snapshot() bindings {
	return bindings{base: b.share()}
}

// each calls f with every binding the scope holds as each is called, until f
// returns false. The bindings are read before f is first called, so f may
// write the scope, and may snapshot it -- which freezes, and may merge, the
// maps a walk made as it went would be reading. Its callers are rare (an
// effect's teardown, a test finding its component), so the list is not a
// cost a call pays.
func (b *bindings) each(f func(sym ir.Symbol, v any) bool) {
	type binding struct {
		sym ir.Symbol
		v   any
	}
	var all []binding
	for sym, v := range b.own {
		if !isGone(v) {
			all = append(all, binding{sym, v})
		}
	}
	for l := b.base; l != nil; l = l.next {
		for sym, v := range l.m {
			if !isGone(v) && !b.shadowed(sym, l) {
				all = append(all, binding{sym, v})
			}
		}
	}
	for _, x := range all {
		if !f(x.sym, x.v) {
			return
		}
	}
}

// shadowed reports whether a map over the layer at binds or unbinds sym.
func (b *bindings) shadowed(sym ir.Symbol, at *layer) bool {
	if _, ok := b.own[sym]; ok {
		return true
	}
	for l := b.base; l != at; l = l.next {
		if _, ok := l.m[sym]; ok {
			return true
		}
	}
	return false
}
