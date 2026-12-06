package ir

import "reflect"

// Ref is a reference to a declaration owned elsewhere: the callee of a call,
// the component of an instance, the declaration a name resolved to. It is
// what closes every cycle in the IR (Rewrite lists the edges).
//
// A reference is not read bare. The declaration it names is the checked one
// wherever the body holding it is shared, and a build's own copy of that
// declaration is another pointer (Of), so which one a reader gets depends on
// who is reading: In answers for a view. Raw is the pointer as stored, for
// the code that makes and keeps the IR -- this package, the checker, which
// runs before any build -- and is otherwise a read that has yet to say whose
// it is.
type Ref[T comparable] struct {
	Raw T
}

// RefTo is a reference to decl.
func RefTo[T comparable](decl T) Ref[T] { return Ref[T]{Raw: decl} }

// View is what a reference is read under: a build's package, or a checked
// package, under which a reference reads as stored.
type View interface {
	viewBuild() *Build
}

func (p *Package) viewBuild() *Build {
	if p == nil {
		return nil
	}
	return p.Build
}

// shared is a declaration that can say whether it is a checked one a build
// shares, without reflection.
type shared interface {
	Shared() bool
}

// In is the declaration r names as v holds it: a build's own copy under a
// build, the declaration as stored under anything else.
func (r Ref[T]) In(v View) T {
	var zero T
	if r.Raw == zero || v == nil {
		return r.Raw
	}
	b := v.viewBuild()
	if b == nil {
		return r.Raw
	}
	if s, ok := any(r.Raw).(shared); ok && !s.Shared() {
		return r.Raw
	}
	rv := reflect.ValueOf(r.Raw)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return r.Raw
	}
	// The copy the build has, and never a new one: a declaration the build
	// holds no copy of is one it shares whole, with the body that names it
	// and the parameters and locals that body binds by pointer.
	if sh, ok := b.shells[rv.Pointer()]; ok {
		return sh.Interface().(T)
	}
	return r.Raw
}

// IsNil reports whether r names nothing.
func (r Ref[T]) IsNil() bool {
	var zero T
	return r.Raw == zero
}

// SymRef is a reference to the declaration a name resolved to, whatever kind
// of declaration it is.
func SymRef(sym Symbol) Ref[Symbol] { return Ref[Symbol]{Raw: sym} }

// AsRef is r as a reference to a declaration of kind T, where that is the
// kind of declaration it names. It reads nothing of the declaration, so it
// asks for no view.
func AsRef[T comparable](r Ref[Symbol]) (Ref[T], bool) {
	decl, ok := r.Raw.(T)
	return Ref[T]{Raw: decl}, ok
}
