package ir

import (
	"reflect"
	"strings"
	"sync"
)

// RewriteTypes replaces, in place, every *Type held anywhere in the IR
// reachable from root -- a field, a slice element, a map value -- with f of
// it, where f returns a different type. f sees the whole type and answers for
// what it holds; RewriteTypes does not descend into one.
//
// A type is held in more places than any walk over the IR's nodes names: an
// expression's type, a declaration's, a signature's, a field's, a cell of an
// analysis. So the walk is the cloner's, by reflection over the object graph,
// and it reaches whatever a new IR kind adds without being told.
//
// A frozen declaration is left alone, and nothing under it is visited: it is
// a library load's, which every check and every build share (see Freeze).
// So is a package other than root that is the library's or frozen: a
// namespace a call names holds the library package it imports, and through
// that package's imports and overrides a node instance, which no Frozen flag
// guards, reaches a library slot. A target's package is not frozen until a
// check merges its overrides, so the path says it is the library's. A
// scheme's package, which the build makes, is rewritten with the program. win32's placement retyped `sngl:ui/draw`'s once
// `sngl:platform/win32/api` imported `sngl:language/go`.
func RewriteTypes(root any, f func(*Type) *Type) {
	w := typeRewriters.Get().(*typeRewriter)
	w.f, w.root = f, nil
	if p, ok := root.(*Package); ok {
		w.root = p
	}
	w.walk(reflect.ValueOf(root))
	clear(w.seen)
	w.f, w.root = nil, nil
	typeRewriters.Put(w)
}

// typeRewriters keeps a walk's visited set and its struct plans for the next
// one. A build rewrites its package's types half a dozen times, and a set
// made afresh each time -- one entry per pointer in the package -- was a
// third of what the golden suite allocated; the plans are of the IR's Go
// types, which no walk changes.
var typeRewriters = sync.Pool{New: func() any {
	return &typeRewriter{seen: map[uintptr]bool{}, plans: map[reflect.Type]*rewritePlan{}}
}}

var packagePtrType = reflect.TypeFor[*Package]()

type typeRewriter struct {
	seen map[uintptr]bool
	f    func(*Type) *Type
	root *Package
	// plans is each struct type's rewritePlan, made the first time the walk
	// meets the type: asked per value, the field checks were most of a
	// golden's lowering.
	plans map[reflect.Type]*rewritePlan
	infos map[reflect.Type]*rewriteInfo
}

// rewritePlan is what the walk visits of one struct type: the exported
// fields that can hold a *Type, less a declaration's package and a reference
// the cloner shares, and the index of its Frozen flag (promoted from
// DeclInfo, on a declaration), or nil.
type rewritePlan struct {
	fields []int
	frozen []int
}

func (w *typeRewriter) planFor(t reflect.Type) *rewritePlan {
	if p, ok := w.plans[t]; ok {
		return p
	}
	p := &rewritePlan{}
	if f, ok := t.FieldByName("Frozen"); ok && f.Type.Kind() == reflect.Bool {
		p.frozen = f.Index
	}
	kinds := planOf(t)
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() || kinds[i] == fieldDeclPkg || kinds[i] == fieldShare {
			continue
		}
		switch f.Type.Kind() {
		case reflect.Pointer, reflect.Interface, reflect.Struct, reflect.Slice, reflect.Array, reflect.Map:
			p.fields = append(p.fields, i)
		}
	}
	w.plans[t] = p
	return p
}

// rewriteInfo is what the walk asks of one type, once: whether it is the
// IR's, its plan where it is a struct, and whether it is a statement or an
// expression, or a declaration that can say it is shared.
type rewriteInfo struct {
	ir, node, decl bool
	plan           *rewritePlan
}

func (w *typeRewriter) info(t reflect.Type) *rewriteInfo {
	if in, ok := w.infos[t]; ok {
		return in
	}
	in := &rewriteInfo{ir: isIRType(t)}
	if in.ir && t.Kind() == reflect.Struct {
		in.plan = w.planFor(t)
		in.node = isNodeType(t)
		in.decl = isDeclInfoType(t)
	}
	if w.infos == nil {
		w.infos = map[reflect.Type]*rewriteInfo{}
	}
	w.infos[t] = in
	return in
}

func (w *typeRewriter) walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || v.Type() == typePtrType {
			return
		}
		in := w.info(v.Type().Elem())
		if !in.ir {
			return
		}
		if v.Type() == packagePtrType {
			if p := v.Interface().(*Package); p != w.root && (p.Frozen || p.Swept && p.Build == nil || strings.HasPrefix(p.Path, "sngl:")) {
				return
			}
		}
		// A statement or an expression is held in one place, and what
		// closes a cycle is a declaration: only the rest is remembered.
		if !in.node {
			if w.seen[v.Pointer()] {
				return
			}
			w.seen[v.Pointer()] = true
		}
		e := v.Elem()
		if in.plan == nil {
			w.walk(e)
			return
		}
		if i := in.plan.frozen; i != nil && e.FieldByIndex(i).Bool() {
			return
		}
		// A checked declaration a shared build reads, whatever its load
		// says of it: a target package's stays open to later checks.
		if in.decl && v.Interface().(interface{ Shared() bool }).Shared() {
			return
		}
		for _, i := range in.plan.fields {
			w.slot(e.Field(i))
		}
	case reflect.Interface:
		if !v.IsNil() {
			w.walk(v.Elem())
		}
	case reflect.Struct:
		in := w.info(v.Type())
		if in.plan == nil {
			return
		}
		// A declaration's package is where it came from, not part of it,
		// and a reference the cloner shares is no clone's to write
		// (planFor).
		for _, i := range in.plan.fields {
			w.slot(v.Field(i))
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			w.slot(v.Index(i))
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			val := iter.Value()
			if val.Type() == typePtrType {
				if nt := w.replace(val); nt != nil {
					v.SetMapIndex(iter.Key(), reflect.ValueOf(nt))
				}
				continue
			}
			w.walk(val)
		}
	}
}

// slot rewrites a settable value that may hold a *Type itself, or walks
// into what it holds.
func (w *typeRewriter) slot(fv reflect.Value) {
	if fv.Type() == typePtrType {
		if nt := w.replace(fv); nt != nil && fv.CanSet() {
			fv.Set(reflect.ValueOf(nt))
		}
		return
	}
	w.walk(fv)
}

// replace is f's answer for a *Type value, or nil where it keeps the one it
// was handed.
func (w *typeRewriter) replace(v reflect.Value) *Type {
	if v.IsNil() {
		return nil
	}
	t := v.Interface().(*Type)
	if nt := w.f(t); nt != nil && nt != t {
		return nt
	}
	return nil
}
