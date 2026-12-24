package ir

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"unsafe"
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
	w := takeRewriter()
	w.f, w.root = f, nil
	if p, ok := root.(*Package); ok {
		w.root = p
	}
	seen := seenSets.Get().(map[uintptr]bool)
	w.seen = seen
	w.walk(reflect.ValueOf(root))
	clear(seen)
	seenSets.Put(seen)
	w.f, w.root, w.seen = nil, nil, nil
	typeRewriters.Lock()
	typeRewriters.idle = append(typeRewriters.idle, w)
	typeRewriters.Unlock()
}

// seenSets keeps a walk's visited set for the next one: a build rewrites its
// package's types half a dozen times, and a set made afresh each time -- one
// entry per pointer in the package -- was a third of what the golden suite
// allocated. A collection may take one, which is as large as the largest
// package walked.
var seenSets = sync.Pool{New: func() any { return map[uintptr]bool{} }}

// typeRewriters is the walkers no walk is using, each with its plans, which
// are of the IR's Go types and so small, bounded and never stale. They are
// not a sync.Pool's, which every collection empties: the plans were then
// made again several times a build. There are as many as have walked at once.
var typeRewriters struct {
	sync.Mutex
	idle []*typeRewriter
}

func takeRewriter() *typeRewriter {
	typeRewriters.Lock()
	defer typeRewriters.Unlock()
	if n := len(typeRewriters.idle); n > 0 {
		w := typeRewriters.idle[n-1]
		typeRewriters.idle = typeRewriters.idle[:n-1]
		return w
	}
	return &typeRewriter{infos: map[reflect.Type]*rewriteInfo{}, held: map[unsafe.Pointer]heldType{}, scratch: map[reflect.Type][]reflect.Value{}}
}

type typeRewriter struct {
	seen map[uintptr]bool
	f    func(*Type) *Type
	root *Package
	// infos is what the walk knows of each Go type it has met.
	infos map[reflect.Type]*rewriteInfo
	// held is what an interface holds, by its first word: the address of the
	// type, or of the table pairing it with the interface, either of which
	// stands for one Go type for as long as the process runs.
	held map[unsafe.Pointer]heldType
	// scratch is the values a map's are read into, by type.
	scratch map[reflect.Type][]reflect.Value
}

// typeID names a Go type by the address of its descriptor, which is what a
// reflect.Type holds: a key a map looks up without hashing an interface.
func typeID(t reflect.Type) uintptr { return reflect.ValueOf(t).Pointer() }

// rewriteInfo is what the walk asks of one type, once: whether it is the
// IR's, whether it is a statement or an expression, where a declaration says
// it is frozen or shared, and the slots of a struct that can hold a *Type.
type rewriteInfo struct {
	t             reflect.Type
	ir, node, pkg bool
	// frozen and decl are the offsets of a struct's Frozen flag and of its
	// DeclInfo, or -1.
	frozen, decl int
	// slots is made at the first visit (slotsOf), a struct's own type being
	// one its slots can lead back to.
	slots   []typeSlot
	planned bool
}

// typeSlot is one place in a struct the walk visits, by its offset: the
// exported fields that can hold a *Type, less a declaration's package, a
// reference the cloner shares and a struct that is not the IR's (a position).
// A struct held by value is not a slot; its own slots are, at their offsets
// in the struct that holds it.
//
// The walk is over memory rather than reflect.Values: a build makes nine of
// them over everything it holds, and stepping through reflect was four fifths
// of each. What a slot is, reflect still says, once per type, so a field
// added to the IR is walked without being told of here.
type typeSlot struct {
	off  uintptr
	kind slotKind
	// in is what a pointer slot points at, or a structs slot holds.
	in *rewriteInfo
	// t is the slot's own type, for an interface and for slotOther.
	t reflect.Type
	// word and holds are the first word an interface slot last held and what
	// it says: a node's AST is always the node's own kind of syntax.
	word  unsafe.Pointer
	holds heldType
}

type slotKind uint8

const (
	slotType     slotKind = iota // *Type
	slotPointer                  // *T, T the IR's
	slotIface                    // an interface
	slotTypes                    // []*Type
	slotPointers                 // []*T
	slotIfaces                   // []an interface
	slotStructs                  // []T, T an IR struct
	slotOther                    // a map, or a list or array of lists: walked through reflect
)

// heldType is what an interface's dynamic type means to the walk: a pointer
// to an IR value to follow (in), a value to walk through reflect (slow), or
// neither -- nothing to visit, which a *Type is too, an interface being no
// slot the walk writes one in.
type heldType struct {
	in    *rewriteInfo
	slow  bool
	known bool
}

// ifaceWords is an interface value as the runtime lays it out: what says the
// type, and the value, which is the pointer itself where that type is one.
type ifaceWords struct{ typ, data unsafe.Pointer }

func (w *typeRewriter) info(t reflect.Type) *rewriteInfo {
	if in, ok := w.infos[t]; ok {
		return in
	}
	in := &rewriteInfo{t: t, ir: isIRType(t), pkg: t == packageType, frozen: -1, decl: -1}
	w.infos[t] = in
	if in.ir && t.Kind() == reflect.Struct {
		in.node = isNodeType(t)
		if idx := frozenIndex(t); idx != nil {
			in.frozen = offsetOf(t, idx)
		}
		if isDeclInfoType(t) {
			f, _ := t.FieldByName("DeclInfo")
			in.decl = offsetOf(t, f.Index)
		}
	}
	return in
}

// offsetOf is where the field of t at index is, through structs embedded by
// value: one embedded by pointer is somewhere else.
func offsetOf(t reflect.Type, index []int) int {
	var off uintptr
	for _, i := range index {
		if t.Kind() != reflect.Struct {
			panic(fmt.Sprintf("ir: %s embeds a declaration's marks by pointer", t))
		}
		f := t.Field(i)
		off += f.Offset
		t = f.Type
	}
	return int(off)
}

// slotsOf appends the slots of the IR struct t, which stands at off.
func (w *typeRewriter) slotsOf(out []typeSlot, t reflect.Type, off uintptr) []typeSlot {
	kinds := planOf(t)
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() || kinds[i] == fieldDeclPkg || kinds[i] == fieldShare {
			continue
		}
		at := off + f.Offset
		if f.Type.Kind() == reflect.Struct {
			if isIRType(f.Type) {
				out = w.slotsOf(out, f.Type, at)
			}
			continue
		}
		if s, ok := w.slotOf(f.Type); ok {
			s.off = at
			out = append(out, s)
		}
	}
	return out
}

// slotOf is the slot a field of type t, which is no struct, is, and whether
// it can hold anything the walk visits.
func (w *typeRewriter) slotOf(t reflect.Type) (typeSlot, bool) {
	switch t.Kind() {
	case reflect.Pointer:
		if t == typePtrType {
			return typeSlot{kind: slotType}, true
		}
		return typeSlot{kind: slotPointer, in: w.info(t.Elem())}, isIRType(t.Elem())
	case reflect.Interface:
		return typeSlot{kind: slotIface, t: t}, true
	case reflect.Slice:
		e := t.Elem()
		switch e.Kind() {
		case reflect.Pointer:
			if e == typePtrType {
				return typeSlot{kind: slotTypes}, true
			}
			return typeSlot{kind: slotPointers, in: w.info(e.Elem())}, isIRType(e.Elem())
		case reflect.Interface:
			return typeSlot{kind: slotIfaces, t: e}, true
		case reflect.Struct:
			return typeSlot{kind: slotStructs, in: w.info(e)}, isIRType(e)
		case reflect.Slice, reflect.Array, reflect.Map:
			return typeSlot{kind: slotOther, t: t}, true
		}
	case reflect.Array, reflect.Map:
		switch t.Elem().Kind() {
		case reflect.Pointer, reflect.Interface, reflect.Struct, reflect.Slice, reflect.Array, reflect.Map:
			return typeSlot{kind: slotOther, t: t}, true
		}
	}
	return typeSlot{}, false
}

// walk visits a value reflect hands it: the root, and what a map, an array
// or a value held in an interface holds.
func (w *typeRewriter) walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || v.Type() == typePtrType {
			return
		}
		w.pointer(v.UnsafePointer(), w.info(v.Type().Elem()))
	case reflect.Interface:
		if !v.IsNil() {
			w.walk(v.Elem())
		}
	case reflect.Struct:
		in := w.info(v.Type())
		if !in.ir {
			return
		}
		if !v.CanAddr() {
			// An interface's value is no slot to write: what it points at is
			// walked, off a copy.
			c := reflect.New(v.Type()).Elem()
			c.Set(v)
			v = c
		}
		w.fields(v.Addr().UnsafePointer(), in)
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			e := v.Index(i)
			if e.Type() != typePtrType {
				w.walk(e)
			} else if nt := w.replace(e.Interface().(*Type)); nt != nil && e.CanSet() {
				e.Set(reflect.ValueOf(nt))
			}
		}
	case reflect.Map:
		if v.Len() == 0 {
			return
		}
		// Each value is read into one the walk keeps for the map's type:
		// asked for with MapIter.Value, each was an allocation.
		t := v.Type().Elem()
		val := w.takeScratch(t)
		iter := v.MapRange()
		for iter.Next() {
			val.SetIterValue(iter)
			if t != typePtrType {
				w.walk(val)
			} else if nt := w.replace(val.Interface().(*Type)); nt != nil {
				v.SetMapIndex(iter.Key(), reflect.ValueOf(nt))
			}
		}
		val.SetZero()
		w.scratch[t] = append(w.scratch[t], val)
	}
}

// takeScratch is a settable value of type t that no map being walked is
// using.
func (w *typeRewriter) takeScratch(t reflect.Type) reflect.Value {
	if free := w.scratch[t]; len(free) > 0 {
		w.scratch[t] = free[:len(free)-1]
		return free[len(free)-1]
	}
	return reflect.New(t).Elem()
}

// pointer walks what the non-nil p points at, in being what the walk knows
// of that type.
func (w *typeRewriter) pointer(p unsafe.Pointer, in *rewriteInfo) {
	if !in.ir {
		return
	}
	if in.pkg {
		if q := (*Package)(p); q != w.root && (q.Frozen || q.Swept && q.Build == nil || strings.HasPrefix(q.Path, "sngl:")) {
			return
		}
	}
	// A statement or an expression is held in one place, and what
	// closes a cycle is a declaration: only the rest is remembered.
	if !in.node {
		if w.seen[uintptr(p)] {
			return
		}
		w.seen[uintptr(p)] = true
	}
	if in.t.Kind() != reflect.Struct {
		w.walk(reflect.NewAt(in.t, p).Elem())
		return
	}
	if in.frozen >= 0 && *(*bool)(unsafe.Add(p, in.frozen)) {
		return
	}
	// A checked declaration a shared build reads, whatever its load
	// says of it: a target package's stays open to later checks.
	if in.decl >= 0 && (*DeclInfo)(unsafe.Add(p, in.decl)).Shared() {
		return
	}
	w.fields(p, in)
}

// fields visits each slot of the struct at p.
func (w *typeRewriter) fields(p unsafe.Pointer, in *rewriteInfo) {
	if !in.planned {
		in.slots, in.planned = w.slotsOf(nil, in.t, 0), true
	}
	for i := range in.slots {
		s := &in.slots[i]
		at := unsafe.Add(p, s.off)
		switch s.kind {
		case slotType:
			w.typeAt((**Type)(at))
		case slotPointer:
			if q := *(*unsafe.Pointer)(at); q != nil {
				w.pointer(q, s.in)
			}
		case slotIface:
			w.iface((*ifaceWords)(at), s)
		case slotTypes:
			for j := range *(*[]*Type)(at) {
				w.typeAt(&(*(*[]*Type)(at))[j])
			}
		case slotPointers:
			for _, q := range *(*[]unsafe.Pointer)(at) {
				if q != nil {
					w.pointer(q, s.in)
				}
			}
		case slotIfaces:
			list := *(*[]ifaceWords)(at)
			for j := range list {
				w.iface(&list[j], s)
			}
		case slotStructs:
			// The list's header is the same whatever it holds; its length
			// counts elements of the size its own type has.
			list := *(*[]struct{})(at)
			base := unsafe.Pointer(unsafe.SliceData(list))
			for j := range len(list) {
				w.fields(unsafe.Add(base, uintptr(j)*s.in.t.Size()), s.in)
			}
		case slotOther:
			w.walk(reflect.NewAt(s.t, at).Elem())
		}
	}
}

func (w *typeRewriter) typeAt(at **Type) {
	if nt := w.replace(*at); nt != nil {
		*at = nt
	}
}

// iface visits what the interface at x holds, which slot s describes.
func (w *typeRewriter) iface(x *ifaceWords, s *typeSlot) {
	if x.typ == nil {
		return
	}
	h := s.holds
	if x.typ != s.word {
		h = w.held[x.typ]
		if !h.known {
			h = w.heldIn(reflect.NewAt(s.t, unsafe.Pointer(x)).Elem().Elem().Type())
			w.held[x.typ] = h
		}
		s.word, s.holds = x.typ, h
	}
	switch {
	case h.in != nil:
		if x.data != nil {
			w.pointer(x.data, h.in)
		}
	case h.slow:
		w.walk(reflect.NewAt(s.t, unsafe.Pointer(x)).Elem().Elem())
	}
}

func (w *typeRewriter) heldIn(t reflect.Type) heldType {
	h := heldType{known: true}
	switch {
	case t.Kind() != reflect.Pointer:
		h.slow = true
	case t != typePtrType && isIRType(t.Elem()):
		h.in = w.info(t.Elem())
	}
	return h
}

// replace is f's answer for a type, or nil where it keeps the one it was
// handed.
func (w *typeRewriter) replace(t *Type) *Type {
	if t == nil {
		return nil
	}
	if nt := w.f(t); nt != nil && nt != t {
		return nt
	}
	return nil
}
