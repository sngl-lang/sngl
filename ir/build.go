package ir

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"sync"
	"unsafe"
)

// ShareBuilds selects the shared build: a build reads the checked package and
// the library where they stand and copies a declaration only when it writes
// it (NewBuild), where ClonePackageFor copies everything a target reaches
// before the first pass runs. It is the SNGL_SHARE environment variable while
// the passes are moved over, and goes when the clone does.
var ShareBuilds = os.Getenv("SNGL_SHARE") != ""

// BuildOf is the package one target's build works on: NewBuild's under
// ShareBuilds, ClonePackageFor's otherwise.
func BuildOf(pkg *Package, platform, language string) *Package {
	if ShareBuilds {
		return NewBuild(pkg, platform, language)
	}
	return ClonePackageFor(pkg, platform, language)
}

// Build is one target's view of a checked package it shares with every other
// build: which declarations it has a copy of, and which of those copies it
// has made wholly its own.
//
// The IR is two kinds of thing. A *declaration* is what something else points
// at -- a func, a component, a var, a parameter, a struct -- through a
// reference edge (Call.Func, Ident.Sym, Type.Decl; the list on Rewrite), and
// the graph is cyclic only through those. A *body* is the statements and
// expressions a declaration owns, a tree nothing outside points into.
//
// A reference edge always holds the checked declaration, and a build reads
// what it names through Of, which answers with the build's *shell*: a copy of
// the declaration's own struct, made the first time the build asks and the
// same one ever after, so a declaration has one pointer in a build once
// resolved. A shell's fields are the build's to write. Its body is still the
// checked one, shared and frozen, until Own copies it; a mutating walk owns
// each declaration it enters.
type Build struct {
	root *Package
	// made is the shells in the order they were made.
	made []reflect.Value
	// making is the shells copyOf has not finished.
	making map[uintptr]bool
	// queue is the shells of functions and components whose bodies the build
	// has yet to make its own, which it does before the call that made them
	// returns to its caller (leave): no pass sees a body the build has not
	// read. depth counts the calls in progress.
	queue    []reflect.Value
	depth    int
	draining bool
	only     target
	// shells maps a checked struct's address to the build's copy of it, a
	// pointer value of the same type; canon maps a copy's address back.
	shells map[uintptr]reflect.Value
	canon  map[uintptr]reflect.Value
	// owned holds each shell whose body is the build's own.
	owned map[uintptr]bool
	pkgs  map[*Package]*Package
	// types maps a checked type to the build's: the same type with the
	// declaration it names, and those its parts name, the build's shells.
	types map[*Type]*Type
	// reach is what the target reaches of the library, as ClonePackageFor
	// reads it: a library package's lists hold the build's shells for what
	// it holds and the checked declarations for the rest, which a pass that
	// promotes one copies first (it asks Frozen).
	reach *Reached
	// share is each library declaration the target does not reach. The build
	// has no shell of one: it stays the checked declaration wherever it is
	// named, one pointer, as it does in a clone (unreachedLibrary).
	share map[Symbol]bool
}

// NewBuild is the package a build of pkg for one target works on, in place of
// a copy: pkg's own struct and lists copied, each of its declarations a
// shell, everything under them shared with pkg until written. pkg and the
// library it imports are marked frozen on the way (once), which is what tells
// a walk it has reached something it must not write.
//
// Like ClonePackageFor it installs the overrides pkg reached on the
// declarations they override -- on their shells -- keeping of each override
// map the entry this target picks, and records the declarations it did that
// to (Package.Overridden).
func NewBuild(pkg *Package, platform, language string) *Package {
	if pkg == nil {
		return nil
	}
	FreezeShared(pkg)
	b := &Build{
		only:   target{platform, language},
		shells: map[uintptr]reflect.Value{},
		canon:  map[uintptr]reflect.Value{},
		owned:  map[uintptr]bool{},
		pkgs:   map[*Package]*Package{},
		types:  map[*Type]*Type{},
	}
	for _, t := range []*Type{TypInvalid, TypBool, TypInt, TypFloat, TypString, TypNull, TypVoid} {
		b.types[t] = t
	}
	b.reach = ReachedFrom(pkg, platform, language)
	b.enter()
	b.share = unreachedLibrary(pkg, b.reach)
	b.root = b.pkgShell(pkg)
	out := b.root
	// The package's own body and its output options are written where they
	// stand by the first walk over the package.
	rv := reflect.ValueOf(out).Elem()
	for _, name := range []string{"Body", "Outputs"} {
		b.fix(rv.FieldByName(name), true, true, nil)
	}
	b.installOverlay(pkg.Targets)
	b.installOverlay(pkg.Overlay)
	seen := map[Symbol]bool{}
	note := func(sym Symbol) {
		if !seen[sym] {
			seen[sym] = true
			out.Overridden = append(out.Overridden, sym)
		}
	}
	for _, o := range []Overlay{pkg.Targets, pkg.Overlay} {
		for sym, ov := range o.Overrides {
			if b.share[sym] {
				// An override of a declaration the target does not reach
				// specializes nothing, as a clone drops it from its overlay.
				continue
			}
			if _, ok := pick(b.only, ov.Platform, ov.Language); ok {
				note(Of(out, sym))
			}
		}
	}
	// A declaration carrying an override of its own for this target, as the
	// cloner notes while it copies one.
	for _, sh := range b.made {
		sym, ok := sh.Interface().(Symbol)
		if !ok {
			continue
		}
		if all := OverridesOf(sym); all != nil {
			if _, ok := pick(b.only, all.Platform, all.Language); ok {
				note(sym)
			}
		}
	}
	out.OverriddenFor = b.only.key()
	b.leave()
	LoadLists(out)
	return out
}

func (b *Build) installOverlay(o Overlay) {
	for sym, ov := range o.Overrides {
		if b.share[sym] {
			continue
		}
		var plat, lang *map[string]Override
		switch d := Of(b.root, sym).(type) {
		case *Component:
			plat, lang = &d.PlatformOverrides, &d.LanguageOverrides
		case *Func:
			plat, lang = &d.PlatformOverrides, &d.LanguageOverrides
		default:
			continue
		}
		install(plat, b.pickOverrides(ov.Platform, b.only.platform))
		install(lang, b.pickOverrides(ov.Language, b.only.language))
	}
}

// pickOverrides is the entries of an overlay's override map a build installs:
// this target's, its declarations the build's shells, and every other empty,
// as cloneOverride keeps them.
func (b *Build) pickOverrides(m map[string]Override, key string) map[string]Override {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]Override, len(m))
	for k, ov := range m {
		if key == "" || k != key {
			out[k] = Override{}
			continue
		}
		tmp := reflect.New(reflect.TypeFor[Override]()).Elem()
		tmp.Set(reflect.ValueOf(ov))
		b.fixStruct(tmp, true, false, nil)
		out[k] = tmp.Interface().(Override)
	}
	return out
}

// Of is the build's own sym: its shell, made on first use. sym itself where
// pkg is no shared build's package, where sym is nil, and where sym is
// already the build's -- a shell, or a declaration the build made.
//
// Everything read off a reference edge goes through Of before a field of it is
// read, before it is compared and before it keys a map: the edge holds the
// checked declaration, which a build that has written its shell no longer
// agrees with.
func Of[S any](pkg *Package, sym S) S {
	if pkg == nil || pkg.Build == nil {
		return sym
	}
	v := reflect.ValueOf(sym)
	if !v.IsValid() || v.Kind() != reflect.Pointer || v.IsNil() {
		return sym
	}
	return pkg.Build.of(v).Interface().(S)
}

// Own is Of(pkg, sym) with its body the build's own: every statement and
// expression under it copied, and what it declares -- its parameters, its
// locals, a lambda's -- a shell. A pass calls it before it writes into a
// declaration's body by hand; Rewrite and its kin call it for each declaration
// they enter.
func Own[S any](pkg *Package, sym S) S {
	if pkg == nil || pkg.Build == nil {
		return sym
	}
	v := reflect.ValueOf(sym)
	if !v.IsValid() || v.Kind() != reflect.Pointer || v.IsNil() {
		return sym
	}
	sh := pkg.Build.of(v)
	pkg.Build.own(sh)
	return sh.Interface().(S)
}

// Disown has the next Own of sym look again: a pass that moved shared
// statements into a declaration it had already owned -- an override's body
// swapped in for the declared one -- says so.
func Disown(pkg *Package, sym any) {
	if pkg == nil || pkg.Build == nil {
		return
	}
	if v := reflect.ValueOf(sym); v.IsValid() && v.Kind() == reflect.Pointer && !v.IsNil() {
		delete(pkg.Build.owned, v.Pointer())
	}
}

var packageType = reflect.TypeFor[Package]()

// sharedTypes are the IR structs a build never copies: a type is immutable,
// and a scope is an index a build reads names through (and resolves what it
// finds with Of).
var sharedTypes = map[reflect.Type]bool{
	reflect.TypeFor[Type]():          true,
	reflect.TypeFor[Scope]():         true,
	reflect.TypeFor[SymbolTable]():   true,
	reflect.TypeFor[Namespace]():     true,
	reflect.TypeFor[PackageOrigin](): true,
}

var nodeIface = reflect.TypeFor[Node]()

func isNodeType(t reflect.Type) bool { return reflect.PointerTo(t).Implements(nodeIface) }

// frozenOf reports whether the struct v points at carries the mark of what a
// build shares, and whether it is set. A node's or a sub-struct's is its
// Frozen field, which only the sweep sets. A declaration's is that the sweep
// has been to it (DeclInfo.SweptAt) and a package's that it was swept: their
// own Frozen flags are the library load's, and say whether a check may still
// write them, which the sweep must not answer.
func frozenOf(v reflect.Value) (has, frozen bool) {
	t := v.Type().Elem()
	if t == packageType {
		p := v.Interface().(*Package)
		return true, p.Swept && p.Build == nil
	}
	if isDeclInfoType(t) {
		return true, v.Interface().(interface{ Shared() bool }).Shared()
	}
	idx := frozenIndex(t)
	if idx == nil {
		return false, false
	}
	return true, v.Elem().FieldByIndex(idx).Bool()
}

// Shared reports whether the declaration is a checked one a shared build
// reads and does not write: the sweep has marked it, at this address, so a
// build's copy of it is not.
func (d *DeclInfo) Shared() bool {
	return d != nil && d.SweptAt == uintptr(unsafe.Pointer(d))
}

var frozenIndexes sync.Map // reflect.Type -> []int

func frozenIndex(t reflect.Type) []int {
	if i, ok := frozenIndexes.Load(t); ok {
		return i.([]int)
	}
	var idx []int
	if t.Kind() == reflect.Struct {
		if f, ok := t.FieldByName("Frozen"); ok && f.Type.Kind() == reflect.Bool {
			idx = f.Index
		}
	}
	frozenIndexes.Store(t, idx)
	return idx
}

func (b *Build) enter() { b.depth++ }

// leave ends a call into the build, and the outermost one reads the bodies
// of the declarations the call took shells of.
func (b *Build) leave() {
	b.depth--
	if b.depth > 0 || b.draining {
		return
	}
	b.draining = true
	defer func() { b.draining = false }()
	for len(b.queue) > 0 {
		sh := b.queue[0]
		b.queue = b.queue[1:]
		b.ownWith(sh, nil)
	}
}

// of is the build's copy of the struct v points at.
func (b *Build) of(v reflect.Value) reflect.Value {
	p := v.Pointer()
	if sh, ok := b.shells[p]; ok {
		return sh
	}
	b.enter()
	defer b.leave()
	t := v.Type().Elem()
	if t == packageType {
		return reflect.ValueOf(b.pkgShell(v.Interface().(*Package)))
	}
	if !isIRType(t) || sharedTypes[t] || t.Kind() != reflect.Struct {
		return v
	}
	if has, frozen := frozenOf(v); !has || !frozen {
		return v
	}
	if len(b.share) > 0 {
		if sym, ok := v.Interface().(Symbol); ok && b.share[sym] {
			return v
		}
	}
	return b.copyOf(v)
}

// copyOf makes and records the build's copy of the shared struct v points at:
// the struct itself, with what it holds directly the build's too -- its
// lists, its parameters and props and state as shells -- and its statements
// and expressions still shared.
func (b *Build) copyOf(v reflect.Value) reflect.Value {
	// v may be the slot the caller is about to write the copy into; what is
	// recorded as the checked declaration must not follow that write.
	v = reflect.ValueOf(v.Interface())
	nv := reflect.New(v.Type().Elem())
	nv.Elem().Set(v.Elem())
	if idx := frozenIndex(v.Type().Elem()); idx != nil {
		nv.Elem().FieldByIndex(idx).SetBool(false)
	}
	b.shells[v.Pointer()] = nv
	b.canon[nv.Pointer()] = v
	b.made = append(b.made, nv)
	// Until the lists below are the shell's own, it still holds the checked
	// declaration's, and making them so can come back around to this shell
	// -- its package's shell lists the type whose method names it. Owning it
	// then would write through those lists, so that waits for the copy.
	if b.making == nil {
		b.making = map[uintptr]bool{}
	}
	b.making[nv.Pointer()] = true
	b.fixStruct(nv.Elem(), true, false, nil)
	delete(b.making, nv.Pointer())
	switch nv.Interface().(type) {
	case *Func, *Component:
		// The body is read when the outermost call returns, not here: it
		// names declarations whose shells are still being made.
		b.queue = append(b.queue, nv)
	default:
		// A var, a parameter, a context, a struct: what it holds is small and
		// names little, so it is the build's at once.
		b.own(nv)
	}
	return nv
}

// Unloaded stands for the body of a declaration a build has a shell of and
// has not yet copied: a func's Block or a component's Stmts holds one in
// place of the checked statements, which name checked declarations and are
// not the build's to read. Own puts the build's copy there, and a walk that
// enters the declaration, or is handed the list holding this, does that
// first. It is no statement a pass knows, so one that indexes a body it never
// asked for fails on it.
type Unloaded struct {
	Decl  Symbol `json:"-"`
	Build *Build `json:"-"`
}

func (*Unloaded) irNode()      {}
func (*Unloaded) stmtNode()    {}
func (*Unloaded) shared() bool { return false }

// loaded is stmts, or the body it stands for once its declaration is the
// build's own, and whether it stood for one.
func loaded(stmts []Stmt) ([]Stmt, bool) {
	if len(stmts) != 1 {
		return stmts, false
	}
	u, ok := stmts[0].(*Unloaded)
	if !ok {
		return stmts, false
	}
	u.Build.own(reflect.ValueOf(u.Decl))
	switch d := u.Decl.(type) {
	case *Func:
		return d.Block, true
	case *Component:
		return d.Stmts, true
	}
	return nil, true
}

// own makes the body under the shell sh the build's.
func (b *Build) own(sh reflect.Value) {
	p := sh.Pointer()
	if b.owned[p] {
		return
	}
	if _, frozen := frozenOf(sh); frozen {
		panic(fmt.Sprintf("ir: owning %s, which is shared: resolve it with Of first", sh.Type()))
	}
	b.ownWith(sh, nil)
}

// ownWith is own under the set of declarations an enclosing body declares;
// nil for a declaration owned on its own account, whose set is its own.
func (b *Build) ownWith(sh reflect.Value, own map[uintptr]bool) {
	p := sh.Pointer()
	if b.owned[p] {
		return
	}
	if _, frozen := frozenOf(sh); frozen {
		// A checked declaration the build has no shell of -- one the target
		// does not reach -- is nobody's to own.
		return
	}
	if b.making[p] {
		// Its lists are still the checked declaration's; copyOf queues it.
		return
	}
	b.enter()
	defer b.leave()
	b.owned[p] = true
	b.restore(sh)
	if own == nil {
		own = b.ownSet(sh)
	}
	b.fixStruct(sh.Elem(), false, true, own)
}

// restore puts the checked body back where a shell holds a placeholder for
// it, as a list of its own, for own to copy.
func (b *Build) restore(sh reflect.Value) {
	canon, ok := b.canon[sh.Pointer()]
	if !ok {
		return
	}
	switch d := sh.Interface().(type) {
	case *Func:
		if _, is := unloadedOf(d.Block); is {
			d.Block = slices.Clone(canon.Interface().(*Func).Block)
		}
	case *Component:
		if _, is := unloadedOf(d.Stmts); is {
			d.Stmts = slices.Clone(canon.Interface().(*Component).Stmts)
		}
	}
}

func unloadedOf(stmts []Stmt) (*Unloaded, bool) {
	if len(stmts) != 1 {
		return nil, false
	}
	u, ok := stmts[0].(*Unloaded)
	return u, ok
}

// ownSet is what the declaration sh is a shell of declares in its own text,
// by the checked declaration's address: the declarations Own copies with it.
func (b *Build) ownSet(sh reflect.Value) map[uintptr]bool {
	own := map[uintptr]bool{}
	switch d := sh.Interface().(type) {
	case *Func:
		own = ownDecls(d)
	case *Component:
		own = ownComponentDecls(d)
	case *Var:
		addOwnDecls(own, []Stmt{&Return{Value: d.Init}})
	case *Param:
		addOwnDecls(own, []Stmt{&Return{Value: d.Default}})
	case *Context:
		addOwnDecls(own, []Stmt{&Return{Value: d.Default}})
	case *StructDef:
		for _, f := range d.Fields {
			if f != nil {
				addOwnDecls(own, []Stmt{&Return{Value: f.Default}})
			}
		}
		for _, f := range d.Methods {
			for k := range ownDecls(f) {
				own[k] = true
			}
		}
	case *EnumDef:
		for _, m := range d.Members {
			if m != nil {
				addOwnDecls(own, []Stmt{&Return{Value: m.Value}})
			}
		}
	}
	// The sets are of what the shell holds now -- shells of what the checked
	// declaration declared -- so they are keyed back to the checked addresses
	// a body still names.
	for k := range own {
		if c, ok := b.canon[k]; ok {
			own[c.Pointer()] = true
		}
	}
	return own
}

// fix makes what the settable slot holds the build's. fresh says the struct
// the slot is in was just copied from a shared one, so what it points at is
// shared: a list is copied, and a struct that is neither a declaration nor a
// node -- a prop, a match arm, a slot's content -- with it. deep says to copy
// statements and expressions too, and own is then the declarations the body
// declares, which become shells where every other is left a reference.
func (b *Build) fix(slot reflect.Value, fresh, deep bool, own map[uintptr]bool) {
	switch slot.Kind() {
	case reflect.Pointer:
		if slot.IsNil() {
			return
		}
		t := slot.Type().Elem()
		if slot.Type() == typePtrType {
			if deep && slot.CanSet() {
				slot.Set(reflect.ValueOf(b.typeOf(slot.Interface().(*Type))))
			}
			return
		}
		if !isIRType(t) || sharedTypes[t] || t.Kind() != reflect.Struct {
			return
		}
		if t == packageType {
			if slot.CanSet() {
				slot.Set(reflect.ValueOf(b.pkgShell(slot.Interface().(*Package))))
			}
			return
		}
		switch {
		case isNodeType(t):
			if !deep {
				return
			}
			if _, frozen := frozenOf(slot); frozen {
				nv := reflect.New(t)
				nv.Elem().Set(slot.Elem())
				nv.Elem().FieldByIndex(frozenIndex(t)).SetBool(false)
				slot.Set(nv)
				b.fixStruct(nv.Elem(), true, true, own)
				return
			}
			b.fixStruct(slot.Elem(), false, true, own)
		case isDeclType(t):
			if !deep {
				slot.Set(b.of(slot))
				return
			}
			// A reference in a body the build owns names the build's shell,
			// so a reader follows it without asking. What the body itself
			// declares -- a local, a lambda -- is owned with it.
			p := slot.Pointer()
			if c, ok := b.canon[p]; ok {
				p = c.Pointer()
			}
			sh := b.of(slot)
			slot.Set(sh)
			if own[p] {
				b.ownWith(sh, own)
			}
		default:
			if sh, ok := b.shells[slot.Pointer()]; ok {
				slot.Set(sh)
				return
			}
			// What is neither a declaration nor a node -- a prop, a match
			// arm, a slot's content -- is copied with the struct that holds
			// it. One carrying a mark says for itself whether it is shared;
			// one without is shared exactly where its holder was just copied.
			has, frozen := frozenOf(slot)
			if _, mine := b.canon[slot.Pointer()]; mine || (has && !frozen) {
				b.fixStruct(slot.Elem(), false, deep, own)
				return
			}
			if !has && !fresh {
				return
			}
			nv := reflect.New(t)
			nv.Elem().Set(slot.Elem())
			if has {
				nv.Elem().FieldByIndex(frozenIndex(t)).SetBool(false)
			}
			b.shells[slot.Pointer()] = nv
			b.canon[nv.Pointer()] = reflect.ValueOf(slot.Interface())
			slot.Set(nv)
			b.fixStruct(nv.Elem(), true, deep, own)
		}
	case reflect.Interface:
		if slot.IsNil() {
			return
		}
		e := slot.Elem()
		if e.Kind() != reflect.Pointer {
			return
		}
		tmp := reflect.New(e.Type()).Elem()
		tmp.Set(e)
		b.fix(tmp, fresh, deep, own)
		if tmp.Pointer() != e.Pointer() {
			slot.Set(tmp)
		}
	case reflect.Struct:
		if isIRType(slot.Type()) {
			b.fixStruct(slot, fresh, deep, own)
		}
	case reflect.Slice:
		if slot.IsNil() || !holdsIR(slot.Type().Elem()) {
			if fresh && !slot.IsNil() && slot.CanSet() {
				slot.Set(cloneSlice(slot))
			}
			return
		}
		if fresh && slot.CanSet() {
			slot.Set(cloneSlice(slot))
		}
		for i := range slot.Len() {
			b.fix(slot.Index(i), fresh, deep, own)
		}
	case reflect.Array:
		for i := range slot.Len() {
			b.fix(slot.Index(i), fresh, deep, own)
		}
	case reflect.Map:
		if slot.IsNil() {
			return
		}
		kt, vt := slot.Type().Key(), slot.Type().Elem()
		if !holdsIR(kt) && !holdsIR(vt) {
			if fresh && slot.CanSet() {
				out := reflect.MakeMapWithSize(slot.Type(), slot.Len())
				iter := slot.MapRange()
				for iter.Next() {
					out.SetMapIndex(iter.Key(), iter.Value())
				}
				slot.Set(out)
			}
			return
		}
		out := reflect.MakeMapWithSize(slot.Type(), slot.Len())
		iter := slot.MapRange()
		for iter.Next() {
			k := reflect.New(kt).Elem()
			k.Set(iter.Key())
			b.fix(k, fresh, deep, own)
			val := reflect.New(vt).Elem()
			val.Set(iter.Value())
			b.fix(val, fresh, deep, own)
			out.SetMapIndex(k, val)
		}
		if slot.CanSet() {
			slot.Set(out)
		}
	}
}

func cloneSlice(s reflect.Value) reflect.Value {
	out := reflect.MakeSlice(s.Type(), s.Len(), s.Len())
	reflect.Copy(out, s)
	return out
}

var holdsIRTypes sync.Map // reflect.Type -> bool

// holdsIR reports whether a value of type t can hold an IR struct a build
// would copy, so a list of strings or of positions is not walked.
func holdsIR(t reflect.Type) bool {
	if v, ok := holdsIRTypes.Load(t); ok {
		return v.(bool)
	}
	holdsIRTypes.Store(t, false) // a recursive type answers through its other fields
	out := false
	switch t.Kind() {
	case reflect.Interface:
		out = true
	case reflect.Pointer, reflect.Slice, reflect.Array:
		e := t.Elem()
		out = (e.Kind() == reflect.Struct && isIRType(e)) || holdsIR(e)
	case reflect.Map:
		out = holdsIR(t.Key()) || holdsIR(t.Elem())
	case reflect.Struct:
		if isIRType(t) {
			for field := range t.Fields() {
				if field.IsExported() && holdsIR(field.Type) {
					out = true
					break
				}
			}
		}
	}
	holdsIRTypes.Store(t, out)
	return out
}

func (b *Build) fixStruct(sv reflect.Value, fresh, deep bool, own map[uintptr]bool) {
	t := sv.Type()
	for i, kind := range planOf(t) {
		f := sv.Field(i)
		if !f.CanSet() {
			continue
		}
		switch kind {
		case fieldSkip, fieldShare:
			continue
		case fieldDeclPkg:
			if !f.IsNil() {
				f.Set(reflect.ValueOf(b.pkgShell(f.Interface().(*Package))))
			}
			continue
		case fieldPlatformOverrides, fieldLanguageOverrides:
			if fresh && !f.IsNil() {
				key := b.only.platform
				if kind == fieldLanguageOverrides {
					key = b.only.language
				}
				out := reflect.MakeMapWithSize(f.Type(), f.Len())
				iter := f.MapRange()
				for iter.Next() {
					if key != "" && iter.Key().String() == key {
						val := reflect.New(f.Type().Elem()).Elem()
						val.Set(iter.Value())
						b.fix(val, true, deep, own)
						out.SetMapIndex(iter.Key(), val)
					} else {
						out.SetMapIndex(iter.Key(), reflect.Zero(f.Type().Elem()))
					}
				}
				f.Set(out)
				continue
			}
		}
		if !holdsIR(f.Type()) {
			if fresh && f.Kind() == reflect.Slice && !f.IsNil() {
				f.Set(cloneSlice(f))
			}
			continue
		}
		b.fix(f, fresh, deep, own)
	}
}

// pkgShell is the build's copy of the package q: its struct and its lists.
// The declarations of the program's own packages are shells; a library
// package's are left as checked, since a build reaches few of them and reads
// each through Of.
func (b *Build) pkgShell(q *Package) *Package {
	if q == nil {
		return nil
	}
	if sh, ok := b.pkgs[q]; ok {
		return sh
	}
	if q.Build == b {
		return q
	}
	b.enter()
	defer b.leave()
	np := new(Package)
	*np = *q
	np.Frozen = false
	np.Build = b
	b.pkgs[q] = np
	b.pkgs[np] = np
	np.Overridden, np.OverriddenFor = nil, ""
	rv := reflect.ValueOf(np).Elem()
	for i := range rv.NumField() {
		f := rv.Field(i)
		name := rv.Type().Field(i).Name
		switch name {
		case "Symbols", "Overlay", "Targets", "Build", "Origin", "Frozen", "Swept":
			continue
		case "Imports":
			imps := make([]*Import, len(q.Imports))
			for j, imp := range q.Imports {
				if imp == nil {
					continue
				}
				// The import is the build's with what it holds: a scheme
				// import lists the functions and vars it declared
				// (Import.Native), which a pass asks of a call by identity.
				ni := new(Import)
				*ni = *imp
				ni.Frozen = false
				b.fixStruct(reflect.ValueOf(ni).Elem(), true, false, nil)
				ni.Pkg = b.pkgShell(imp.Pkg)
				imps[j] = ni
			}
			np.Imports = imps
			continue
		case "PointsTo":
			np.PointsTo = b.pointsTo(q.PointsTo)
			continue
		case "Body", "Outputs":
			if f.Kind() == reflect.Slice && !f.IsNil() {
				f.Set(cloneSlice(f))
			}
			continue
		}
		if q.Library {
			switch f.Kind() {
			case reflect.Slice:
				if !f.IsNil() {
					f.Set(cloneSlice(f))
					if et := f.Type().Elem(); et.Kind() == reflect.Pointer && isDeclType(et.Elem()) {
						for j := range f.Len() {
							e := f.Index(j)
							if sym, ok := e.Interface().(Symbol); ok && !e.IsNil() && !b.share[sym] {
								e.Set(b.of(e))
							}
						}
					}
				}
			case reflect.Map:
				if !f.IsNil() {
					out := reflect.MakeMapWithSize(f.Type(), f.Len())
					iter := f.MapRange()
					for iter.Next() {
						out.SetMapIndex(iter.Key(), iter.Value())
					}
					f.Set(out)
				}
			}
			continue
		}
		b.fix(f, true, false, nil)
	}
	return np
}

// pointsTo is the checker's funcvar analysis keyed by the build's
// declarations and types: a slot is named by a parameter, a function, a local
// or a struct's type, and a body the build owns names the build's.
func (b *Build) pointsTo(in *PointsToInfo) *PointsToInfo {
	if in == nil {
		return nil
	}
	key := func(k PointsToKey) PointsToKey {
		if k.Var != nil {
			k.Var = b.of(reflect.ValueOf(k.Var)).Interface().(*Var)
		}
		if k.Param != nil {
			k.Param = b.of(reflect.ValueOf(k.Param)).Interface().(*Param)
		}
		if k.Func != nil {
			k.Func = b.of(reflect.ValueOf(k.Func)).Interface().(*Func)
		}
		if k.LocalVar != nil {
			k.LocalVar = b.of(reflect.ValueOf(k.LocalVar)).Interface().(*LocalVar)
		}
		if k.Type != nil {
			k.Type = b.typeOf(k.Type)
		}
		return k
	}
	out := NewPointsToInfo()
	for k, fns := range in.Sites {
		own := make([]*Func, len(fns))
		for i, fn := range fns {
			own[i] = b.of(reflect.ValueOf(fn)).Interface().(*Func)
		}
		out.Sites[key(k)] = own
	}
	for k, c := range in.SlotColor {
		out.SlotColor[key(k)] = c
	}
	return out
}

// ownerBuild is the build d's package is a shared build's package of, or nil.
func ownerBuild(p *Package) *Build {
	if p == nil {
		return nil
	}
	return p.Build
}

var sweepMu sync.Mutex

// FreezeShared marks pkg and every package it reaches as shared: each
// declaration and each statement and expression under one gets its Frozen
// mark, which is how Of tells a checked declaration from a build's and how a
// mutating walk tells it has reached something it may not write. A package is
// swept once; a build of a program whose library another build has swept
// sweeps only the program.
//
// NewBuild calls it; a caller that fingerprints the checked package around a
// build calls it first, so that the marks are not what the build changed.
func FreezeShared(pkg *Package) {
	if pkg == nil {
		return
	}
	sweepMu.Lock()
	defer sweepMu.Unlock()
	s := &sweeper{seen: map[uintptr]bool{}, again: map[*Package]bool{}}
	// A target's package stays open to the checks after the one that loaded
	// it, which merge their overrides into it (libCache.freezeLoaded); what
	// one of them added since the last sweep is marked now.
	for p := range openPackages {
		if p.Frozen {
			delete(openPackages, p)
			continue
		}
		s.again[p] = true
	}
	for p := range s.again {
		s.walk(reflect.ValueOf(p))
	}
	if !pkg.Swept {
		s.walk(reflect.ValueOf(pkg))
	}
	for _, p := range s.pkgs {
		p.Swept = true
		if p.Library && !p.Frozen {
			openPackages[p] = true
		}
	}
}

// openPackages is each library package swept while a check could still write
// it. Guarded by sweepMu.
var openPackages = map[*Package]bool{}

type sweeper struct {
	seen map[uintptr]bool
	pkgs []*Package
	// again is the packages to walk though they were swept.
	again map[*Package]bool
}

type packaged interface{ declPkg() *Package }

func (d *DeclInfo) declPkg() *Package { return d.Pkg }

type swept interface{ markSwept() bool }

// markSwept marks the declaration swept and reports whether it already was.
func (d *DeclInfo) markSwept() bool {
	self := uintptr(unsafe.Pointer(d))
	was := d.SweptAt == self
	d.SweptAt = self
	return was
}

func (s *sweeper) walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		t := v.Type().Elem()
		// A scope is walked like the rest: a builtin type's methods are
		// reached through one and nothing else.
		if !isIRType(t) || t.Kind() != reflect.Struct || t == reflect.TypeFor[Build]() {
			return
		}
		if s.seen[v.Pointer()] {
			return
		}
		s.seen[v.Pointer()] = true
		switch {
		case t == packageType:
			p := v.Interface().(*Package)
			if p.Build != nil || p.Swept && !s.again[p] {
				return
			}
			if !p.Swept {
				s.pkgs = append(s.pkgs, p)
			}
		case isDeclInfoType(t):
			d := v.Interface().(interface {
				swept
				packaged
			})
			if d.markSwept() && !s.again[d.declPkg()] {
				return
			}
			// The load's own word that a declaration is not to be written
			// is given too, where the load will not write it again: a pass
			// that asks a declaration it found by name whether it is the
			// library's (Frozen) is answered for a program's as well. A
			// target package still open to later checks keeps its own.
			if p := d.declPkg(); p == nil || !p.Library || p.Frozen {
				v.Elem().FieldByIndex(frozenIndex(t)).SetBool(true)
			}
		case t == reflect.TypeFor[Scope]():
			// Walked for what it names; its Frozen is the load's.
		default:
			if idx := frozenIndex(t); idx != nil {
				f := v.Elem().FieldByIndex(idx)
				if f.Bool() {
					// Marked by an earlier sweep, with everything under it.
					return
				}
				f.SetBool(true)
			}
		}
		s.walk(v.Elem())
	case reflect.Interface:
		if !v.IsNil() {
			s.walk(v.Elem())
		}
	case reflect.Struct:
		if !isIRType(v.Type()) {
			return
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() && holdsIR(v.Type().Field(i).Type) {
				s.walk(v.Field(i))
			}
		}
	case reflect.Slice, reflect.Array:
		if !holdsIR(v.Type().Elem()) {
			return
		}
		for i := range v.Len() {
			s.walk(v.Index(i))
		}
	case reflect.Map:
		if !holdsIR(v.Type().Key()) && !holdsIR(v.Type().Elem()) {
			return
		}
		iter := v.MapRange()
		for iter.Next() {
			s.walk(iter.Key())
			s.walk(iter.Value())
		}
	}
}

// isDeclInfoType reports whether t carries DeclInfo, whose Frozen flag Freeze
// sets on its own: it does not say the sweep has been under the declaration.
func isDeclInfoType(t reflect.Type) bool {
	f, ok := t.FieldByName("DeclInfo")
	return ok && f.Anonymous
}

// resolveLists has each of pkg's declaration lists hold the build's shells: a
// pass that adds a checked declaration to one -- a library type the program
// came to need -- adds a reference, and a walk over the package writes what
// the lists hold.
func (b *Build) resolveLists(pkg *Package) {
	for i, x := range pkg.Structs {
		pkg.Structs[i] = Of(pkg, x)
	}
	for i, x := range pkg.Enums {
		pkg.Enums[i] = Of(pkg, x)
	}
	for i, x := range pkg.Units {
		pkg.Units[i] = Of(pkg, x)
	}
	for i, x := range pkg.Consts {
		pkg.Consts[i] = Of(pkg, x)
	}
	for i, x := range pkg.BuildConsts {
		pkg.BuildConsts[i] = Of(pkg, x)
	}
	for i, x := range pkg.Vars {
		pkg.Vars[i] = Of(pkg, x)
	}
	for i, x := range pkg.Funcs {
		pkg.Funcs[i] = Of(pkg, x)
	}
	for i, x := range pkg.Components {
		pkg.Components[i] = Of(pkg, x)
	}
}

// typeOf is the build's t: t itself where it names no declaration, and
// otherwise a copy naming the build's shells, one per checked type. A type is
// immutable and shared, so a body the build owns would otherwise reach a
// checked declaration through every expression in it.
func (b *Build) typeOf(t *Type) *Type {
	if t == nil {
		return nil
	}
	if nt, ok := b.types[t]; ok {
		return nt
	}
	if !t.Any(func(c *Type) bool { return c.Decl != nil }) && t.Sig == nil {
		b.types[t] = t
		return t
	}
	nt := new(Type)
	*nt = *t
	b.types[t] = nt
	b.types[nt] = nt
	b.fixStruct(reflect.ValueOf(nt).Elem(), true, true, nil)
	return nt
}

// ownNode is the build's copy of the shared node n and everything under it,
// naming the build's declarations.
func (b *Build) ownNode(n Node) Node {
	b.enter()
	defer b.leave()
	slot := reflect.New(nodeIface).Elem()
	slot.Set(reflect.ValueOf(n))
	b.fix(slot, false, true, nil)
	return slot.Interface().(Node)
}

// Loaded is f with its body the build's own where f is a shared build's
// shell that has not read it yet, and f as it stands otherwise. Code that
// reads a body where it stands -- indexes Block, ranges over it, asks whether
// it is one return -- asks first; a walk does it for itself.
func (f *Func) Loaded() *Func {
	if f != nil {
		loaded(f.Block)
	}
	return f
}

// Loaded is Func.Loaded for a component's Stmts.
func (c *Component) Loaded() *Component {
	if c != nil {
		loaded(c.Stmts)
	}
	return c
}

// LoadAll makes every body the build has a shell of the build's own, and
// every body those name, until none is left unread: what a reader that
// follows references by hand -- a backend -- needs before it starts.
func LoadAll(pkg *Package) {
	if pkg == nil || pkg.Build == nil {
		return
	}
	b := pkg.Build
	b.resolveLists(pkg)
	for {
		var todo []reflect.Value
		for _, sh := range b.shells {
			if b.owned[sh.Pointer()] {
				continue
			}
			switch sh.Interface().(type) {
			case *Func, *Component:
				todo = append(todo, sh)
			}
		}
		if len(todo) == 0 {
			return
		}
		for _, sh := range todo {
			b.own(sh)
		}
	}
}

// IsShared reports whether n is a checked package's node, which a build
// copies before writing.
func IsShared(n Node) bool { return n != nil && n.shared() }

// declShared reports whether sym is a checked declaration, which a build
// reads through its shell.
func declShared(sym any) bool {
	switch d := sym.(type) {
	case *Param:
		return d != nil && d.Frozen
	case *LoopVar:
		return d != nil && d.Frozen
	case *SlotDecl:
		return d != nil && d.Frozen
	case interface{ Shared() bool }:
		v := reflect.ValueOf(d)
		return v.Kind() == reflect.Pointer && !v.IsNil() && d.Shared()
	}
	return false
}

// resolveRefs has the reference edges of n, a node the build owns, name the
// build's shells. A body the build copied already does; a node a pass made
// from what it read off a checked body, or found by name in a scope, may not,
// and a mutating walk settles each node it visits.
func (b *Build) resolveRefs(n Node) {
	switch x := n.(type) {
	case *Ident:
		if declShared(x.Sym) {
			x.Sym = b.of(reflect.ValueOf(x.Sym)).Interface().(Symbol)
		}
	case *Call:
		if declShared(x.Func) {
			x.Func = b.of(reflect.ValueOf(x.Func)).Interface().(*Func)
		}
	case *NodeInst:
		if declShared(x.Component) {
			x.Component = b.of(reflect.ValueOf(x.Component)).Interface().(*Component)
		}
	case *StructLit:
		if declShared(x.Def) {
			x.Def = b.of(reflect.ValueOf(x.Def)).Interface().(*StructDef)
		}
	case *ContextRead:
		if declShared(x.Ref) {
			x.Ref = b.of(reflect.ValueOf(x.Ref)).Interface().(*Context)
		}
	case *ContextProvider:
		if declShared(x.Ref) {
			x.Ref = b.of(reflect.ValueOf(x.Ref)).Interface().(*Context)
		}
	case *Closure:
		if declShared(x.Func) {
			x.Func = b.of(reflect.ValueOf(x.Func)).Interface().(*Func)
		}
	case *LocalVar:
		if declShared(x.Sym) {
			x.Sym = b.of(reflect.ValueOf(x.Sym)).Interface().(*Var)
		}
	}
}

// SharedRefs describes up to limit reference edges under the bodies pkg's
// build owns that still name a checked declaration rather than the build's
// shell: what a pass left behind by building a node from something it read
// off the checked package. Empty for a package that is no shared build's.
// It is a debugging aid for moving passes to the shared build.
func SharedRefs(pkg *Package, limit int) []string {
	if pkg == nil || pkg.Build == nil {
		return nil
	}
	b := pkg.Build
	var out []string
	note := func(in, edge string, sym any) {
		if len(out) < limit && declShared(sym) {
			name := ""
			if s, ok := sym.(Symbol); ok {
				name = s.SymName()
			}
			out = append(out, fmt.Sprintf("%s: %s names checked %T %s", in, edge, sym, name))
		}
	}
	check := func(in string, root any) {
		w := walker{visit: func(n Node) error {
			if n.shared() {
				if len(out) < limit {
					out = append(out, fmt.Sprintf("%s: holds a shared %T", in, n))
				}
				return SkipDir
			}
			switch x := n.(type) {
			case *Ident:
				note(in, "Ident "+x.Name, x.Sym)
			case *Call:
				note(in, "Call", x.Func)
			case *NodeInst:
				note(in, "NodeInst "+x.Name, x.Component)
			case *StructLit:
				note(in, "StructLit", x.Def)
			case *ContextRead:
				note(in, "ContextRead", x.Ref)
			case *Closure:
				note(in, "Closure", x.Func)
			case *LocalVar:
				note(in, "LocalVar "+x.Name, x.Sym)
			}
			return nil
		}}
		switch r := root.(type) {
		case []Stmt:
			if _, un := unloadedOf(r); !un {
				w.stmts(r)
			}
		case Expr:
			w.expr(r)
		}
	}
	var fn func(in string, f *Func)
	fn = func(in string, f *Func) {
		if f == nil {
			return
		}
		if f.Shared() {
			if len(out) < limit {
				out = append(out, fmt.Sprintf("%s: the list holds checked func %s", in, f.Name))
			}
			return
		}
		for _, p := range f.Params {
			if p != nil && p.Frozen && len(out) < limit {
				out = append(out, fmt.Sprintf("%s func %s: checked param %s", in, f.Name, p.Name))
			}
		}
		check(in+" func "+f.Name, f.Block)
	}
	for _, f := range pkg.Funcs {
		fn("pkg", f)
	}
	for _, c := range pkg.Components {
		if c == nil {
			continue
		}
		if c.Shared() {
			if len(out) < limit {
				out = append(out, "pkg: the list holds checked component "+c.Name)
			}
			continue
		}
		check("component "+c.Name, c.Stmts)
		for _, f := range c.Funcs {
			fn("component "+c.Name, f)
		}
		for _, v := range c.Vars {
			if v != nil {
				check("component "+c.Name+" var "+v.Name, v.Init)
			}
		}
	}
	for _, v := range pkg.Vars {
		if v != nil {
			check("var "+v.Name, v.Init)
		}
	}
	check("pkg body", pkg.Body)
	_ = b
	return out
}

// LoadLists makes the body of every declaration pkg lists the build's own:
// its funcs, its components and their methods. A pass reads the bodies of the
// program's declarations where they stand, all over, so between passes none
// of them is a placeholder; a library declaration the program only names
// stays unread until something asks (Loaded, Own, a walk).
func LoadLists(pkg *Package) {
	if pkg == nil || pkg.Build == nil {
		return
	}
	b := pkg.Build
	b.resolveLists(pkg)
	for _, f := range pkg.Funcs {
		if f != nil {
			b.loadDecl(reflect.ValueOf(f))
		}
	}
	for _, c := range pkg.Components {
		if c == nil {
			continue
		}
		b.loadDecl(reflect.ValueOf(c))
		for _, f := range c.Funcs {
			if f != nil {
				b.loadDecl(reflect.ValueOf(f))
			}
		}
	}
}

// loadDecl owns the shell sh where it is one and is not yet owned.
func (b *Build) loadDecl(sh reflect.Value) {
	if _, mine := b.canon[sh.Pointer()]; mine && !b.owned[sh.Pointer()] {
		b.own(sh)
	}
}

// Unswept describes up to limit structs reachable from pkg that carry a
// Frozen mark FreezeShared left unset, each with the path of fields that
// reaches it: a debugging aid for the sweep itself.
func Unswept(pkg *Package, limit int) []string {
	var out []string
	seen := map[uintptr]bool{}
	var walk func(v reflect.Value, path string)
	walk = func(v reflect.Value, path string) {
		if len(out) >= limit {
			return
		}
		switch v.Kind() {
		case reflect.Pointer:
			if v.IsNil() || !isIRType(v.Type().Elem()) || v.Type().Elem().Kind() != reflect.Struct || v.Type().Elem() == buildType {
				return
			}
			if seen[v.Pointer()] {
				return
			}
			seen[v.Pointer()] = true
			if p, ok := v.Interface().(*Package); ok && p.Build != nil {
				return
			}
			switch d := v.Interface().(type) {
			case *Package:
				path += fmt.Sprintf("<%s lib=%v swept=%v frozen=%v %p>", d.Path, d.Library, d.Swept, d.Frozen, d)
			case *Func:
				path += fmt.Sprintf("<%s frozen=%v sweptat=%v %p>", d.Name, d.Frozen, d.SweptAt != 0, d)
			}
			if has, frozen := frozenOf(v); has && !frozen && v.Type().Elem() != reflect.TypeFor[Scope]() {
				out = append(out, fmt.Sprintf("%s (%s)", path, v.Type()))
				return
			}
			walk(v.Elem(), path)
		case reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem(), path)
			}
		case reflect.Struct:
			if !isIRType(v.Type()) {
				return
			}
			for i := range v.NumField() {
				if v.Type().Field(i).IsExported() {
					walk(v.Field(i), path+"."+v.Type().Field(i).Name)
				}
			}
		case reflect.Slice, reflect.Array:
			for i := range v.Len() {
				walk(v.Index(i), path+"[]")
			}
		case reflect.Map:
			iter := v.MapRange()
			for iter.Next() {
				walk(iter.Key(), path+"{key}")
				walk(iter.Value(), path+"{}")
			}
		}
	}
	walk(reflect.ValueOf(pkg), "pkg")
	return out
}

// namesShared reports whether a reference edge of n names a checked
// declaration (resolveRefs).
func namesShared(n Node) bool {
	switch x := n.(type) {
	case *Ident:
		return declShared(x.Sym)
	case *Call:
		return declShared(x.Func)
	case *NodeInst:
		return declShared(x.Component)
	case *StructLit:
		return declShared(x.Def)
	case *ContextRead:
		return declShared(x.Ref)
	case *ContextProvider:
		return declShared(x.Ref)
	case *Closure:
		return declShared(x.Func)
	case *LocalVar:
		return declShared(x.Sym)
	}
	return false
}
