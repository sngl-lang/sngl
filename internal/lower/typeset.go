package lower

import (
	"sync"

	"duckfam.us/sngl/ir"
)

// typeSet is the types a package holds, each once, in the order a walk first
// meets them. A package holds some ten slots for each type, and the passes
// that copy a declaration per instantiation ask one question after another of
// the same types, most of which most builds answer with nothing: asked of the
// set, a rewrite that changes no type walks nothing.
//
// A set says what the package held when it was made. It is for rewrites made
// one after another, and is let go of before anything else writes the
// package.
type typeSet struct {
	pkg   *ir.Package
	types []*ir.Type
}

func typesOf(pkg *ir.Package) *typeSet {
	s := &typeSet{pkg: pkg}
	seen := takeTypeMap()
	defer dropTypeMap(seen)
	ir.RewriteTypes(pkg, func(t *ir.Type) *ir.Type {
		s.add(seen, t)
		return t
	})
	return s
}

// heldTypes hands a set from one pass to the one run right after it, where
// nothing has written the package between them: a third pass put between the
// two makes its own.
type heldTypes struct {
	set  *typeSet
	left bool
}

// leave keeps s, which is what the package holds as the pass ends, for the
// next. A pass run outside Lower has nowhere to leave one.
func (h *heldTypes) leave(s *typeSet) {
	if h != nil {
		h.set, h.left = s, true
	}
}

// of is the set the pass before left, or pkg's made now.
func (h *heldTypes) of(pkg *ir.Package) *typeSet {
	if h != nil && h.set != nil && h.set.pkg == pkg {
		return h.set
	}
	return typesOf(pkg)
}

// passed is told a pass has run.
func (h *heldTypes) passed() {
	if !h.left {
		h.set = nil
	}
	h.left = false
}

func (s *typeSet) add(seen map[*ir.Type]*ir.Type, t *ir.Type) {
	if _, ok := seen[t]; !ok {
		seen[t] = t
		s.types = append(s.types, t)
	}
}

// typeMaps keeps the maps a set is made and rewritten with for the next.
var typeMaps = sync.Pool{New: func() any { return map[*ir.Type]*ir.Type{} }}

func takeTypeMap() map[*ir.Type]*ir.Type { return typeMaps.Get().(map[*ir.Type]*ir.Type) }

func dropTypeMap(m map[*ir.Type]*ir.Type) {
	clear(m)
	typeMaps.Put(m)
}

// rewrite is ir.RewriteTypes of the package with f, which answers the same
// for a type each time it is asked. The set is then of what f left.
func (s *typeSet) rewrite(f func(*ir.Type) *ir.Type) {
	to := takeTypeMap()
	defer dropTypeMap(to)
	changed := false
	for _, t := range s.types {
		nt := f(t)
		if nt == nil {
			nt = t
		}
		to[t] = nt
		changed = changed || nt != t
	}
	if !changed {
		return
	}
	s.types = s.types[:0]
	seen := takeTypeMap()
	defer dropTypeMap(seen)
	ir.RewriteTypes(s.pkg, func(t *ir.Type) *ir.Type {
		// One not in the set is a declaration's f made, or a type f put in a
		// slot the walk reaches twice.
		nt, ok := to[t]
		if !ok {
			if nt = f(t); nt == nil {
				nt = t
			}
			to[t] = nt
		}
		s.add(seen, nt)
		return nt
	})
}
