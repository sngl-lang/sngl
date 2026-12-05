package ir

import (
	"reflect"
	"sync"
)

// irPkgPath is the import path of this package; used by the cloner to decide
// which values to deep-copy (ir types) versus share (AST nodes, platform
// metadata carried in `any` fields, and other foreign types).
var irPkgPath = reflect.TypeFor[Package]().PkgPath()

var declInfoType = reflect.TypeFor[DeclInfo]()

// ClonePackage returns a deep, independent copy of pkg. Every internal
// cross-reference — Ident.Sym, Call.Func, StructLit.Def, Type.Decl, the
// Symbols table, and the LiftedCaptures/AddressedVars maps keyed by node
// pointer — is re-pointed to the corresponding cloned node, so the result
// can be optimized and lowered without mutating the original. This is what
// makes multi-target builds correct: each target lowers its own clone.
//
// What is NOT cloned (shared with the original):
//   - AST backreferences (*ast.*): the AST is immutable across compiler
//     phases, so cloning it would be wasteful and pointless.
//   - The immutable global primitive Type singletons (TypInt, TypString,
//     …): several codegen sites compare against these by pointer identity,
//     so they must stay shared.
//   - Values reached through `any`/interface fields (e.g. the
//     platform-specific data in Type.Meta): treated as opaque metadata.
//
// Cloning works by reflection over the object graph with a pointer-identity
// map, so aliasing and cycles are preserved automatically and new IR node
// kinds need no per-type clone code.
func ClonePackage(pkg *Package) *Package {
	if pkg == nil {
		return nil
	}
	out := newCloner().clone(reflect.ValueOf(pkg)).Interface().(*Package)
	InstallOverlay(out)
	return out
}

// ClonePackageFor is ClonePackage for a clone that one target will build: of
// each declaration's override bodies, only the ones that target can pick are
// copied, so the clone carries no other target's.
//
// A library component carries a body for every target the build names, and a
// clone per target copied all of them for a target that reads one. Nothing in
// a target's build reads another's: the swap (SpecializeForTarget) picks this
// target's entry, and every reader after it asks for this target's key.
//
// The copy records each declaration it carries an override of for that target
// (Package.Overridden), whether the override is its own or the overlay's.
//
// A library declaration the program does not reach (ReachedFrom) is not
// copied: the copy's lists and scopes name the checked one, frozen, and the
// overlays drop its overrides, so nothing in the build specializes it.
func ClonePackageFor(pkg *Package, platform, language string) *Package {
	if pkg == nil {
		return nil
	}
	c := newCloner()
	c.only = &target{platform, language}
	c.share = unreachedLibrary(pkg, ReachedFrom(pkg, platform, language))
	c.overridden = map[Symbol]bool{}
	out := c.clone(reflect.ValueOf(pkg)).Interface().(*Package)
	InstallOverlay(out)
	for _, o := range []Overlay{out.Targets, out.Overlay} {
		for sym, ov := range o.Overrides {
			if _, ok := pick(*c.only, ov.Platform, ov.Language); ok {
				c.noteOverridden(sym)
			}
		}
	}
	out.Overridden, out.OverriddenFor = c.overriddenList, c.only.key()
	return out
}

func (c *cloner) noteOverridden(sym Symbol) {
	if !c.overridden[sym] {
		c.overridden[sym] = true
		c.overriddenList = append(c.overriddenList, sym)
	}
}

// CloneExpr returns a deep, independent copy of one expression, on the same
// terms as ClonePackage. Its use is a value that several call sites splice into
// one tree: later phases mutate IR in place, so they must not share a node.
func CloneExpr(e Expr) Expr {
	if e == nil {
		return nil
	}
	return newCloner().clone(reflect.ValueOf(e)).Interface().(Expr)
}

// CloneExprSharingDecls copies e's expression *spine* while leaving every
// declaration it references shared: a symbol it names (an *ir.Var, *ir.Param,
// *ir.Context, *ir.Component, a *ir.Func a call resolves to), and the *ir.Type
// and *ir.StructDef its nodes are typed by. CloneExpr's rule is the opposite
// and is right for a whole package -- there the declarations are being copied
// too, so a reference re-points to the copy. For one expression they are not:
// a clone whose Ident.Sym pointed at a fresh *ir.Var would name a binding
// nothing declares, and one whose Call.Func pointed at a fresh *ir.Func would
// duplicate the callee.
//
// Its use is an expression several positions splice: later phases rewrite IR
// in place, so the positions must not share a node while naming the same
// declarations. A lambda is the one *ir.Func that is not a reference -- it is
// the expression's own body -- so that one is copied.
func CloneExprSharingDecls(e Expr) Expr {
	if e == nil {
		return nil
	}
	c := newCloner()
	c.shareDecls = true
	return c.clone(reflect.ValueOf(e)).Interface().(Expr)
}

func newCloner() *cloner {
	c := &cloner{seen: map[uintptr]reflect.Value{}}
	// Keep the immutable global primitive Type singletons shared: map each
	// to itself so any pointer to one clones back to the same value.
	for _, t := range []*Type{TypInvalid, TypBool, TypInt, TypFloat, TypString, TypNull, TypVoid} {
		rv := reflect.ValueOf(t)
		c.seen[rv.Pointer()] = rv
	}
	return c
}

type cloner struct {
	// shareDecls leaves a referenced declaration shared rather than copied;
	// see CloneExprSharingDecls.
	shareDecls bool
	// deepNext overrides shareDecls for the next pointer hop alone, which is
	// how a lambda's body is copied while the declarations inside it stay
	// shared.
	deepNext bool
	// seen maps an original pointer address to its clone (as a reflect.Value
	// of the same pointer type), so a node reached from multiple places —
	// e.g. a *Var in pkg.Vars and referenced again via Ident.Sym — clones
	// once and all references share the single clone.
	seen map[uintptr]reflect.Value
	// only, when set, is the target the clone is for: an override map keeps
	// only the entry that target picks. See ClonePackageFor.
	only *target
	// subst and own are InstantiateFunc's: the bindings every type is
	// rewritten under, and the declarations copied although shareDecls is set.
	subst map[string]*Type
	own   map[uintptr]bool
	// overridden collects, for ClonePackageFor, each copy carrying an
	// override for only.
	overridden     map[Symbol]bool
	overriddenList []Symbol
	// share holds the declarations ClonePackageFor leaves shared.
	share map[Symbol]bool
}

var typePtrType = reflect.TypeFor[*Type]()

var buildType = reflect.TypeFor[Build]()

var stmtsType = reflect.TypeFor[[]Stmt]()

var overlayMapType = reflect.TypeFor[map[Symbol]*Overrides]()

func (c *cloner) clone(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		deep := c.deepNext
		c.deepNext = false
		if v.IsNil() {
			return v
		}
		ptr := v.Pointer()
		if cv, ok := c.seen[ptr]; ok {
			return cv
		}
		if c.subst != nil && v.Type() == typePtrType {
			nv := reflect.ValueOf(v.Interface().(*Type).Substitute(c.subst))
			c.seen[ptr] = nv
			return nv
		}
		if c.shareDecls && !deep && !c.own[ptr] && isDeclType(v.Type().Elem()) {
			return v
		}
		if c.share != nil && isDeclType(v.Type().Elem()) {
			if s, ok := v.Interface().(Symbol); ok && c.share[s] {
				return v
			}
		}
		// Share anything that isn't one of our IR types (AST nodes,
		// foreign structs). Returning the original pointer preserves its
		// identity across the whole clone.
		if !isIRType(v.Type().Elem()) || v.Type().Elem() == buildType {
			return v
		}
		nv := reflect.New(v.Type().Elem())
		c.seen[ptr] = nv // register before recursing to handle cycles
		c.cloneInto(nv.Elem(), v.Elem())
		return nv

	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		// Every caller stores the result in a slot of the interface's type,
		// which takes the concrete value as readily as a boxed one.
		return c.clone(v.Elem())

	case reflect.Struct:
		// Only deep-copy our own struct types; share foreign structs
		// (ast.Pos, platform metadata) as-is. This also guarantees we never
		// recurse into a struct with unexported fields.
		if !isIRType(v.Type()) {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		c.cloneStruct(out, v)
		return out

	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		if v.Type() == stmtsType {
			// A body a shared build has not copied yet is copied by that
			// build first: a copy of the placeholder would stand for the body
			// of a declaration no build has a shell of.
			if body, was := loaded(v.Interface().([]Stmt)); was {
				v = reflect.ValueOf(body)
			}
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := 0; i < v.Len(); i++ {
			c.cloneInto(out.Index(i), v.Index(i))
		}
		return out

	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			if c.share != nil && v.Type() == overlayMapType && c.share[iter.Key().Interface().(Symbol)] {
				continue
			}
			out.SetMapIndex(c.clone(iter.Key()), c.clone(iter.Value()))
		}
		return out

	case reflect.Array:
		out := reflect.New(v.Type()).Elem()
		for i := 0; i < v.Len(); i++ {
			c.cloneInto(out.Index(i), v.Index(i))
		}
		return out

	default:
		// Primitives, funcs, chans: value copy is the identity here.
		return v
	}
}

// cloneInto clones v into dst, which is settable. An IR struct is copied where
// it will live rather than built in a temporary and copied there.
func (c *cloner) cloneInto(dst, v reflect.Value) {
	if v.Kind() == reflect.Struct && isIRType(v.Type()) {
		c.cloneStruct(dst, v)
		return
	}
	dst.Set(c.clone(v))
}

func (c *cloner) cloneStruct(out, v reflect.Value) {
	for i, kind := range planOf(v.Type()) {
		c.deepNext = kind == fieldFuncBody
		switch kind {
		case fieldSkip:
			continue
		case fieldDeclPkg:
			p := v.Field(i)
			if cv, ok := c.seen[p.Pointer()]; ok && !p.IsNil() {
				out.Field(i).Set(cv)
			} else {
				out.Field(i).Set(p)
			}
			continue
		case fieldShare:
			out.Field(i).Set(v.Field(i))
			continue
		case fieldPlatformOverrides, fieldLanguageOverrides:
			if c.only != nil {
				key := c.only.platform
				if kind == fieldLanguageOverrides {
					key = c.only.language
				}
				out.Field(i).Set(c.cloneOverride(v.Field(i), key))
				if c.overridden != nil && key != "" && v.Field(i).MapIndex(reflect.ValueOf(key)).IsValid() {
					if sym, ok := out.Addr().Interface().(Symbol); ok {
						c.noteOverridden(sym)
					}
				}
				continue
			}
		}
		c.cloneInto(out.Field(i), v.Field(i))
	}
	c.deepNext = false
}

// fieldKind is what the cloner does with one field of a struct, decided once
// per type: reading a field's name through reflection is most of what a
// struct copy otherwise costs.
type fieldKind uint8

const (
	fieldCopy fieldKind = iota
	// A copy is a build's own, whatever the original's Frozen says.
	fieldSkip
	// A lambda's Func is the expression's own body rather than a declaration
	// it names, so it is copied even in share mode. One hop only: the
	// declarations reached from inside that body are references like any
	// other.
	fieldFuncBody
	// A declaration's package is where it came from, not part of it: the
	// package being cloned maps to its clone, and any other -- a library
	// package -- is shared rather than copied whole.
	fieldDeclPkg
	// A reference to a declaration no clone copies: a parameter's C alias,
	// and the conversion's that reads it, which the checker resolved and
	// whose package may be the library's.
	fieldShare
	fieldPlatformOverrides
	fieldLanguageOverrides
)

var fieldPlans sync.Map // reflect.Type -> []fieldKind

func planOf(t reflect.Type) []fieldKind {
	if p, ok := fieldPlans.Load(t); ok {
		return p.([]fieldKind)
	}
	p := make([]fieldKind, t.NumField())
	for i := range p {
		p[i] = fieldKindOf(t, t.Field(i).Name)
	}
	fieldPlans.Store(t, p)
	return p
}

func fieldKindOf(t reflect.Type, name string) fieldKind {
	switch {
	case name == "Frozen", name == "SweptAt", t == packageType && (name == "Build" || name == "Swept"):
		return fieldSkip
	case name == "Func" && carriesFuncBody(t):
		return fieldFuncBody
	case name == "Pkg" && t == declInfoType:
		return fieldDeclPkg
	case name == "CAlias" && (t == reflect.TypeFor[Param]() || t == reflect.TypeFor[StructField]()), name == "Alias" && t == reflect.TypeFor[CConvert](), name == "ReturnCAlias" && (t == reflect.TypeFor[Func]() || t == reflect.TypeFor[FuncSig]()):
		return fieldShare
	case carriesOverrides(t) && (name == "PlatformOverrides" || name == "Platform"):
		return fieldPlatformOverrides
	case carriesOverrides(t) && (name == "LanguageOverrides" || name == "Language"):
		return fieldLanguageOverrides
	}
	return fieldCopy
}

// carriesOverrides reports whether t is a declaration with per-target
// override maps.
func carriesOverrides(t reflect.Type) bool {
	return t == reflect.TypeFor[Component]() || t == reflect.TypeFor[Func]() || t == reflect.TypeFor[Overrides]()
}

// cloneOverride copies the entry of an override map that key names, and every
// other entry empty: pick reads only its own target's, and a build still asks
// whether a declaration is overridden for some target -- a generated family is
// refused on a target its emitter says nothing about.
func (c *cloner) cloneOverride(m reflect.Value, key string) reflect.Value {
	if m.IsNil() {
		return m
	}
	out := reflect.MakeMapWithSize(m.Type(), m.Len())
	iter := m.MapRange()
	for iter.Next() {
		if key != "" && iter.Key().String() == key {
			out.SetMapIndex(iter.Key(), c.clone(iter.Value()))
		} else {
			out.SetMapIndex(iter.Key(), reflect.Zero(m.Type().Elem()))
		}
	}
	return out
}

// declTypes is what CloneExprSharingDecls shares: the kinds an expression
// *refers* to. Every one is a declaration with an identity a reference is
// matched against -- by pointer, all over the compiler -- so copying it does
// not produce an equivalent expression, it produces one that names nobody.
var declTypes = map[reflect.Type]bool{
	reflect.TypeFor[Var]():       true,
	reflect.TypeFor[Param]():     true,
	reflect.TypeFor[LoopVar]():   true,
	reflect.TypeFor[Func]():      true,
	reflect.TypeFor[Component](): true,
	reflect.TypeFor[Context]():   true,
	reflect.TypeFor[SlotDecl]():  true,
	reflect.TypeFor[StructDef](): true,
	reflect.TypeFor[EnumDef]():   true,
	reflect.TypeFor[UnitDef]():   true,
	reflect.TypeFor[Type]():      true,
}

func isDeclType(t reflect.Type) bool { return declTypes[t] }

// carriesFuncBody reports whether a Func reached through t's "Func" field is
// that expression's body rather than a declaration it calls.
func carriesFuncBody(t reflect.Type) bool {
	return t == reflect.TypeFor[Lambda]() || t == reflect.TypeFor[Closure]()
}

// isIRType reports whether t belongs to this package and should be deep-copied.
func isIRType(t reflect.Type) bool {
	return t.PkgPath() == irPkgPath
}

// CloneStmtsSharingDecls is CloneExprSharingDecls over a statement list: the
// statements and the expressions in them are copied, the declarations they
// name are shared.
func CloneStmtsSharingDecls(stmts []Stmt) []Stmt {
	if stmts == nil {
		return nil
	}
	c := newCloner()
	c.shareDecls = true
	return c.clone(reflect.ValueOf(stmts)).Interface().([]Stmt)
}

// unreachedLibrary is each declaration a library package pkg imports lists
// that reach does not hold. A package the program imports by path is copied
// whole: lowering adds its types to the program (addForeignTypes), reached or
// not, and writes them there.
func unreachedLibrary(pkg *Package, reach *Reached) map[Symbol]bool {
	out := map[Symbol]bool{}
	note := func(s Symbol) {
		if !reach.Has(s) {
			out[s] = true
		}
	}
	seen := map[*Package]bool{pkg: true}
	var walk func(p *Package)
	walk = func(p *Package) {
		for _, imp := range p.Imports {
			q := imp.Pkg
			if q == nil || seen[q] {
				continue
			}
			seen[q] = true
			if !q.Library {
				walk(q)
				continue
			}
			for _, v := range q.Consts {
				note(v)
			}
			for _, v := range q.BuildConsts {
				note(v)
			}
			for _, v := range q.Vars {
				note(v)
			}
			for _, f := range q.Funcs {
				note(f)
			}
			for _, s := range q.Structs {
				note(s)
			}
			for _, e := range q.Enums {
				note(e)
			}
			for _, u := range q.Units {
				note(u)
			}
			for _, x := range q.Contexts {
				note(x)
			}
			for _, comp := range q.Components {
				note(comp)
			}
			walk(q)
		}
	}
	walk(pkg)
	return out
}
