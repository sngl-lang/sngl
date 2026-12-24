package ir

import (
	"reflect"
	"strings"
)

var packagePtrType = reflect.TypeFor[*Package]()

// ReflectRewriteTypes is RewriteTypes as it was written before its plans were
// offsets: the same walk through reflect, one value at a time. It is what
// TestRewriteTypesVisitsAsReflectDoes holds the walk to.
func ReflectRewriteTypes(root any, f func(*Type) *Type) {
	w := &reflectTypeRewriter{f: f, seen: map[uintptr]bool{}, plans: map[reflect.Type]*reflectPlan{}}
	if p, ok := root.(*Package); ok {
		w.root = p
	}
	w.walk(reflect.ValueOf(root))
}

type reflectTypeRewriter struct {
	seen map[uintptr]bool
	f    func(*Type) *Type
	root *Package
	// plans is each struct type's reflectPlan, made the first time the walk
	// meets the type: asked per value, the field checks were most of a
	// golden's lowering.
	plans map[reflect.Type]*reflectPlan
	// infos is keyed by the type's address (typeID): the walk asks once per
	// pointer it visits, and a map keyed by the interface hashed and compared
	// one each time, a quarter of the walk.
	infos map[uintptr]*reflectInfo
}

// reflectPlan is what the walk visits of one struct type: the exported
// fields that can hold a *Type, less a declaration's package, a reference
// the cloner shares and a struct that is not the IR's (a position), and the
// index of its Frozen flag (promoted from DeclInfo, on a declaration), or nil.
type reflectPlan struct {
	fields []reflectField
	frozen []int
}

// reflectField is one field of a plan, with what the walk last learned of the
// value it holds. A field declared as a pointer or a struct holds one type,
// and one declared as an interface nearly always does -- a node's AST is the
// node's own kind of syntax -- so the walk asks its table about a type once
// per field rather than once per value: asked per value, the lookups were a
// quarter of the walk, three in ten of them for syntax and positions it then
// stepped over.
type reflectField struct {
	index int
	kind  reflect.Kind
	// isType says the field is a *Type, which the walk replaces.
	isType bool
	// of is the type info describes: the struct a pointer field points at or
	// a struct field is, or the pointer an interface field last held.
	of   reflect.Type
	info *reflectInfo
}

func (w *reflectTypeRewriter) planFor(t reflect.Type) *reflectPlan {
	if p, ok := w.plans[t]; ok {
		return p
	}
	p := &reflectPlan{}
	if f, ok := t.FieldByName("Frozen"); ok && f.Type.Kind() == reflect.Bool {
		p.frozen = f.Index
	}
	kinds := planOf(t)
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() || kinds[i] == fieldDeclPkg || kinds[i] == fieldShare {
			continue
		}
		pf := reflectField{index: i, kind: f.Type.Kind(), isType: f.Type == typePtrType}
		switch pf.kind {
		case reflect.Pointer:
			pf.of = f.Type.Elem()
		case reflect.Struct:
			if !isIRType(f.Type) {
				// Only a struct of the IR's has a plan, so the walk has
				// nothing to visit in this one.
				continue
			}
			pf.of = f.Type
		case reflect.Interface, reflect.Slice, reflect.Array, reflect.Map:
		default:
			continue
		}
		p.fields = append(p.fields, pf)
	}
	w.plans[t] = p
	return p
}

// reflectInfo is what the walk asks of one type, once: whether it is the
// IR's, its plan where it is a struct, and whether it is a statement or an
// expression, or a declaration that can say it is shared.
type reflectInfo struct {
	ir, node, decl bool
	plan           *reflectPlan
}

func (w *reflectTypeRewriter) info(t reflect.Type) *reflectInfo {
	id := typeID(t)
	if in, ok := w.infos[id]; ok {
		return in
	}
	in := &reflectInfo{ir: isIRType(t)}
	if in.ir && t.Kind() == reflect.Struct {
		in.plan = w.planFor(t)
		in.node = isNodeType(t)
		in.decl = isDeclInfoType(t)
	}
	if w.infos == nil {
		w.infos = map[uintptr]*reflectInfo{}
	}
	w.infos[id] = in
	return in
}

func (w *reflectTypeRewriter) walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || v.Type() == typePtrType {
			return
		}
		w.pointer(v, w.info(v.Type().Elem()))
	case reflect.Interface:
		if !v.IsNil() {
			w.walk(v.Elem())
		}
	case reflect.Struct:
		w.fields(v, w.info(v.Type()))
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

// pointer walks what the non-nil pointer v points at, in being what the walk
// knows of that type.
func (w *reflectTypeRewriter) pointer(v reflect.Value, in *reflectInfo) {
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
	w.fields(e, in)
}

// fields walks each field of the struct sv its plan names. A declaration's
// package is where it came from, not part of it, and a reference the cloner
// shares is no clone's to write (planFor).
func (w *reflectTypeRewriter) fields(sv reflect.Value, in *reflectInfo) {
	if in.plan == nil {
		return
	}
	for i := range in.plan.fields {
		pf := &in.plan.fields[i]
		fv := sv.Field(pf.index)
		switch pf.kind {
		case reflect.Pointer:
			if pf.isType {
				if nt := w.replace(fv); nt != nil && fv.CanSet() {
					fv.Set(reflect.ValueOf(nt))
				}
				continue
			}
			if fv.IsNil() {
				continue
			}
			if pf.info == nil {
				pf.info = w.info(pf.of)
			}
			w.pointer(fv, pf.info)
		case reflect.Struct:
			if pf.info == nil {
				pf.info = w.info(pf.of)
			}
			w.fields(fv, pf.info)
		case reflect.Interface:
			if fv.IsNil() {
				continue
			}
			e := fv.Elem()
			if e.Kind() != reflect.Pointer {
				w.walk(e)
				continue
			}
			// A *Type held as an interface is not a slot the walk writes.
			if e.IsNil() || e.Type() == typePtrType {
				continue
			}
			if t := e.Type(); t != pf.of {
				pf.of, pf.info = t, w.info(t.Elem())
			}
			w.pointer(e, pf.info)
		default:
			w.walk(fv)
		}
	}
}

// slot rewrites a settable value that may hold a *Type itself, or walks
// into what it holds.
func (w *reflectTypeRewriter) slot(fv reflect.Value) {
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
func (w *reflectTypeRewriter) replace(v reflect.Value) *Type {
	if v.IsNil() {
		return nil
	}
	t := v.Interface().(*Type)
	if nt := w.f(t); nt != nil && nt != t {
		return nt
	}
	return nil
}
