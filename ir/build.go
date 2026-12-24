package ir

import (
	"fmt"
	"maps"
	"reflect"
	"sync"
	"sync/atomic"
	"unsafe"
)

// BuildOf is the package one target's build works on: a view of the checked
// package pkg, which the build reads where it stands and shares with every
// other build, holding the build's own copy of each declaration the target
// reaches (newBuild).
//
// A package whose roots are artifacts is built as the one it writes for the
// target (OutputFor): a test of the whole program, a snapshot and a dump
// read the window that root's host holds, as `sngl build` does.
func BuildOf(pkg *Package, platform, language string) *Package {
	return newBuild(pkg, platform, language, OutputFor(pkg, platform, language))
}

// OutputFor is the root pkg writes for a platform and language: its first
// artifact on that platform in that language, or its generic root, which is
// the platform's in whichever language is asked for. An empty platform or
// language matches any, so a build with no target of its own -- the
// interpreter's -- reads the first root. Nil where the package writes none.
func OutputFor(pkg *Package, platform, language string) *Output {
	if pkg == nil {
		return nil
	}
	for _, o := range pkg.Outputs {
		if o.Node == nil {
			continue
		}
		if platform != "" && o.Platform != platform {
			continue
		}
		if language != "" && o.Lang != language && o.Host != nil {
			continue
		}
		return o
	}
	return nil
}

// BuildOfOutput is BuildOf for one of pkg's outputs: the build reads that
// output alone, and an artifact's build renders what its host holds
// (BuildBody).
func BuildOfOutput(pkg *Package, platform, language string, out *Output) *Package {
	return newBuild(pkg, platform, language, out)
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
// checked one, shared and frozen, until a write copies it (Build.own); a mutating walk owns
// each declaration it enters.
type Build struct {
	root *Package
	// holdsT is holdsIR's answers, kept by the build.
	holdsT map[reflect.Type]bool
	// made is the shells in the order they were made.
	made []reflect.Value
	// queue is the shells of functions and components whose bodies the build
	// has yet to make its own, which it does before the call that made them
	// returns to its caller (leave): no pass sees a body the build has not
	// read. depth counts the calls in progress.
	queue    []reflect.Value
	depth    int
	draining bool
	only     target
	// shells maps a checked struct's address to the build's copy of it, a
	// pointer value of the same type; mine is what the build knows of each
	// struct of its own, by its address.
	shells map[uintptr]reflect.Value
	mine   map[uintptr]ownCopy
	pkgs   map[*Package]*Package
	// types maps a checked type to the build's: the same type with the
	// declaration it names, and those its parts name, the build's shells.
	types map[*Type]*Type
	// reach is what the target reaches of the library, which decides what a build
	// has its own of: a library package's lists hold the build's shells for what
	// it holds and the checked declarations for the rest, which a pass that
	// promotes one copies first (it asks Frozen).
	reach *Reached
	// share is each library declaration the target does not reach. The build
	// has no shell of one: it stays the checked declaration wherever it is
	// named, one pointer, as it does in a clone (unreachedLibrary).
	share map[Symbol]bool
	// reached is told each library declaration the build takes a shell of
	// (NoteReached); noted is how far into made it has been told.
	// copies maps a copy a pass made by hand to the checked declaration it
	// is one of (NoteCopy).
	copies  map[uintptr]reflect.Value
	reached func([]Symbol)
	noted   int
	noting  bool
}

// ownCopy is what a build knows of one struct of its own. The three were a
// map each, over the same addresses, and with shells were two fifths of what
// a build's copy allocated.
type ownCopy struct {
	// of is the checked struct it is a copy of, which has its type; nil for
	// a declaration a pass made.
	of unsafe.Pointer
	// owned says its body is the build's own; making that copyOf has not
	// finished it.
	owned, making bool
}

// canon is the checked struct the build's copy at p is of, and whether it is
// a copy of one.
func (b *Build) canon(p uintptr) (unsafe.Pointer, bool) {
	of := b.mine[p].of
	return of, of != nil
}

// shellCounts is the fewest shells a build for each target has ended its
// copy with, which every later one makes too: what a build sizes its maps
// for, grown from nothing they allocated twice what they held.
var shellCounts sync.Map // target -> int

func noteShells(t target, n int) {
	if was, ok := shellCounts.Load(t); !ok || n < was.(int) {
		shellCounts.Store(t, n)
	}
}

// SetReachedHook has f told of the library declarations the build of pkg
// comes to hold, at each NoteReached.
func SetReachedHook(pkg *Package, f func([]Symbol)) {
	if pkg != nil && pkg.Build != nil {
		pkg.Build.reached = f
	}
}

// NoteReached tells the build's hook of each library declaration the build
// has taken a shell of since it last did, and of extra, the copies a pass
// made by hand.
func NoteReached(pkg *Package, extra ...Symbol) {
	if pkg == nil || pkg.Build == nil || pkg.Build.reached == nil {
		return
	}
	b := pkg.Build
	if b.noting {
		return
	}
	b.noting = true
	defer func() { b.noting = false }()
	for {
		var out []Symbol
		for ; b.noted < len(b.made); b.noted++ {
			sym, ok := b.made[b.noted].Interface().(Symbol)
			if !ok {
				continue
			}
			switch sym.(type) {
			case *Func, *Component:
				out = append(out, sym)
			}
		}
		out = append(out, extra...)
		extra = nil
		if len(out) == 0 {
			return
		}
		b.reached(out)
	}
}

// newBuild is the package a build of pkg for one target works on, in place of
// a copy: pkg's own struct and lists copied, each of its declarations a
// shell, everything under them shared with pkg until written. pkg and the
// library it imports are marked frozen on the way (once), which is what tells
// a walk it has reached something it must not write.
//
// It installs the overrides pkg reached on the
// declarations they override -- on their shells -- keeping of each override
// map the entry this target picks, and records the declarations it did that
// to (Package.Overridden).
func newBuild(pkg *Package, platform, language string, sel *Output) *Package {
	if pkg == nil {
		return nil
	}
	FreezeShared(pkg)
	only := target{platform, language}
	size := 0
	if n, ok := shellCounts.Load(only); ok {
		size = n.(int)
	}
	b := &Build{
		only:   only,
		shells: make(map[uintptr]reflect.Value, size),
		mine:   make(map[uintptr]ownCopy, size),
		pkgs:   map[*Package]*Package{},
		types:  make(map[*Type]*Type, size),
	}
	for _, t := range []*Type{TypInvalid, TypBool, TypInt, TypFloat, TypString, TypNull, TypVoid} {
		b.types[t] = t
	}
	b.reach = reachedFrom(pkg, platform, language, sel)
	b.enter()
	b.share = unreachedLibrary(pkg, b.reach)
	b.root = b.pkgShell(pkg)
	out := b.root
	// Another target's output names that target's library, which the
	// build would otherwise hold a copy of; every reader asks for its own.
	kept := out.Outputs[:0]
	for _, o := range out.Outputs {
		if o == sel || sel == nil && b.only.builds(o) {
			kept = append(kept, o)
		}
	}
	out.Outputs = kept
	out.Body = BuildBody(pkg, sel)
	// The package's own body and its output options are written where they
	// stand by the first walk over the package.
	rv := reflect.ValueOf(out).Elem()
	for _, name := range []string{"Body", "Outputs"} {
		b.fix(rv.FieldByName(name), true, true, nil)
	}
	// The build's body is what its artifact's host held, so its own copy of
	// an output names no node.
	for _, o := range out.Outputs {
		if !o.Frozen {
			o.Node, o.Host = nil, nil
		}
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
			if b.share[sym] || !b.reach.Has(sym) {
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
	b.resolveLists(out)
	noteShells(only, len(b.shells))
	return out
}

func (b *Build) installOverlay(o Overlay) {
	for sym, ov := range o.Overrides {
		if b.share[sym] || !b.reach.Has(sym) {
			// The target's overlay overrides declarations of packages the
			// program never imports, which no list above named.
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

// pickOverrides is the entry of an overlay's override map a build installs:
// this target's, its declarations the build's shells. Another target's is
// not held, even empty: which targets a program's packages override a library
// declaration for is the program's, and the declaration's map then read
// differently for two programs of one target.
func (b *Build) pickOverrides(m map[string]Override, key string) map[string]Override {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]Override, len(m))
	for k, ov := range m {
		if key == "" || k != key {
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

// Checked is the checked declaration that sym, the build's, is a shell or a
// noted copy (NoteCopy) of, and sym itself where it is neither: what the
// declaration read as before any build wrote it, the same in every program.
func Checked[S any](pkg *Package, sym S) S {
	if pkg == nil || pkg.Build == nil {
		return sym
	}
	v := reflect.ValueOf(sym)
	if !v.IsValid() || v.Kind() != reflect.Pointer || v.IsNil() {
		return sym
	}
	b := pkg.Build
	if c, ok := b.copies[v.Pointer()]; ok {
		if out, ok := c.Interface().(S); ok {
			return out
		}
	}
	if c, ok := b.canon(v.Pointer()); ok {
		if out, ok := reflect.NewAt(v.Type().Elem(), c).Interface().(S); ok {
			return out
		}
	}
	return sym
}

// NoteCopy records that cp is a copy a pass made of the checked declaration
// of, for Checked to answer.
func NoteCopy(pkg *Package, cp, of any) {
	if pkg == nil || pkg.Build == nil {
		return
	}
	b := pkg.Build
	if b.copies == nil {
		b.copies = map[uintptr]reflect.Value{}
	}
	b.copies[reflect.ValueOf(cp).Pointer()] = reflect.ValueOf(of)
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

// tinfo is what the build asks of one IR struct type, worked out once per
// build: the questions are asked of every value it copies, and each cost a
// lookup in a shared table or a walk of the type's methods.
type tinfo struct {
	// ir says the type is one of the IR's; copyable that it is a struct of
	// the IR's a build copies -- not a type, a scope or a table.
	ir, copyable bool
	// node, decl, declInfo and pkg say which kind of struct it is.
	node, decl, declInfo, pkg bool
	// typ says it is Type, which is not a struct a build copies but one it
	// has its own of (typeOf).
	typ bool
	t   reflect.Type
	// frozen is the index of its Frozen mark, or nil, and frozenAt and
	// declAt the offsets of that mark and of its DeclInfo.
	frozen           []int
	frozenAt, declAt uintptr
	// steps is what a copy does with its fields, in order (fixAt).
	steps []fixStep
}

// fixStep is what the copy does with one field that needs anything done, by
// the field's offset: the copy steps through memory, as RewriteTypes does,
// and reflect says once per type what is there.
type fixStep struct {
	off  uintptr
	kind fixKind
	// t is the field's type, and elem what a pointer, a list's pointers or a
	// list's structs are of. The table is every build's, so elem is found
	// when first asked for (elemInfo): a type can lead back to itself.
	t    reflect.Type
	elem atomic.Pointer[tinfo]
	// plan is the cloner's kind, for a target's overrides.
	plan fieldKind
}

type fixKind uint8

const (
	fixDeclPkg   fixKind = iota // a declaration's package
	fixOverrides                // a map of a declaration's per-target overrides
	fixList                     // a list holding no IR, which a fresh copy has its own of
	fixPointer                  // *T
	fixIface                    // an interface
	fixStructIn                 // T, an IR struct held by value
	fixPointers                 // []*T
	fixIfaces                   // []an interface
	fixStructs                  // []T
	fixOther                    // a map, or a list of lists: through reflect
)

func fixStepsOf(t reflect.Type) []fixStep {
	plan := planOf(t)
	out := make([]fixStep, 0, len(plan))
	add := func(f reflect.StructField, k fixKind, p fieldKind) {
		out = append(out, fixStep{off: f.Offset, kind: k, t: f.Type, plan: p})
	}
	for i, p := range plan {
		f := t.Field(i)
		switch {
		case !f.IsExported(), p == fieldSkip, p == fieldShare:
		case p == fieldDeclPkg:
			add(f, fixDeclPkg, p)
		case p == fieldPlatformOverrides, p == fieldLanguageOverrides:
			add(f, fixOverrides, p)
		case !holdsIR(f.Type):
			if f.Type.Kind() == reflect.Slice {
				add(f, fixList, p)
			}
		default:
			add(f, fixKindOf(f.Type), p)
		}
	}
	return out
}

func fixKindOf(t reflect.Type) fixKind {
	switch t.Kind() {
	case reflect.Pointer:
		return fixPointer
	case reflect.Interface:
		return fixIface
	case reflect.Struct:
		return fixStructIn
	case reflect.Slice:
		switch t.Elem().Kind() {
		case reflect.Pointer:
			return fixPointers
		case reflect.Interface:
			return fixIfaces
		case reflect.Struct:
			return fixStructs
		}
	}
	return fixOther
}

func (b *Build) elemInfo(s *fixStep) *tinfo {
	if ti := s.elem.Load(); ti != nil {
		return ti
	}
	t := s.t
	if s.kind != fixStructIn {
		t = t.Elem()
		if s.kind == fixPointers {
			t = t.Elem()
		}
	}
	ti := b.info(t)
	s.elem.Store(ti)
	return ti
}

func (b *Build) info(t reflect.Type) *tinfo {
	id := typeID(t)
	if ti, ok := (*tinfos.Load())[id]; ok {
		return ti
	}
	ti := &tinfo{ir: isIRType(t), t: t, typ: t == typePtrType.Elem()}
	if t.Kind() == reflect.Struct && ti.ir {
		ti.copyable = !sharedTypes[t]
		ti.pkg = t == packageType
		ti.node = isNodeType(t)
		ti.decl = isDeclType(t)
		ti.declInfo = isDeclInfoType(t)
		ti.frozen = frozenIndex(t)
		if ti.frozen != nil {
			ti.frozenAt = uintptr(offsetOf(t, ti.frozen))
		}
		if ti.declInfo {
			f, _ := t.FieldByName("DeclInfo")
			ti.declAt = uintptr(offsetOf(t, f.Index))
		}
		ti.steps = fixStepsOf(t)
	}
	// The table is read without a lock by every build and replaced whole
	// when a type is added, which happens a few hundred times in a process.
	tinfoMu.Lock()
	defer tinfoMu.Unlock()
	old := *tinfos.Load()
	next := make(map[uintptr]*tinfo, len(old)+1)
	maps.Copy(next, old)
	next[id] = ti
	tinfos.Store(&next)
	return ti
}

var (
	// Keyed by typeID: asked of every value a build copies.
	tinfos  atomic.Pointer[map[uintptr]*tinfo]
	tinfoMu sync.Mutex
)

func init() {
	tinfos.Store(&map[uintptr]*tinfo{})
	heldInfos.Store(&map[unsafe.Pointer]*tinfo{})
}

// holds is holdsIR, remembered by the build.
func (b *Build) holds(t reflect.Type) bool {
	if h, ok := b.holdsT[t]; ok {
		return h
	}
	if b.holdsT == nil {
		b.holdsT = map[reflect.Type]bool{}
	}
	h := holdsIR(t)
	b.holdsT[t] = h
	return h
}

// frozenOf is the package's frozenOf through the build's type table.
func (b *Build) frozenOf(v reflect.Value) (has, frozen bool) {
	return b.info(v.Type().Elem()).frozenOf(v.UnsafePointer())
}

// frozenOf reports whether the struct of ti's type at p carries a mark that
// it is shared, and whether it is.
func (ti *tinfo) frozenOf(p unsafe.Pointer) (has, frozen bool) {
	switch {
	case ti.pkg:
		q := (*Package)(p)
		return true, q.Swept && q.Build == nil
	case ti.declInfo:
		return true, (*DeclInfo)(unsafe.Add(p, ti.declAt)).Shared()
	case ti.frozen != nil:
		return true, *(*bool)(unsafe.Add(p, ti.frozenAt))
	}
	return false, false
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
	for len(b.queue) > 0 {
		sh := b.queue[0]
		b.queue = b.queue[1:]
		b.ownWith(sh, nil)
	}
	b.draining = false
	if b.reached != nil && !b.noting && b.noted < len(b.made) {
		NoteReached(b.root)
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
	if !b.info(t).copyable {
		return v
	}
	if has, frozen := b.frozenOf(v); !has || !frozen {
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
	if idx := b.info(v.Type().Elem()).frozen; idx != nil {
		nv.Elem().FieldByIndex(idx).SetBool(false)
	}
	b.shells[v.Pointer()] = nv
	b.made = append(b.made, nv)
	// Until the lists below are the shell's own, it still holds the checked
	// declaration's, and making them so can come back around to this shell
	// -- its package's shell lists the type whose method names it. Owning it
	// then would write through those lists, so that waits for the copy.
	b.mine[nv.Pointer()] = ownCopy{of: v.UnsafePointer(), making: true}
	b.fixStruct(nv.Elem(), true, false, nil)
	b.mine[nv.Pointer()] = ownCopy{of: v.UnsafePointer()}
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

// own makes the body under the shell sh the build's.
func (b *Build) own(sh reflect.Value) {
	p := sh.Pointer()
	if b.mine[p].owned {
		return
	}
	if _, frozen := b.frozenOf(sh); frozen {
		panic(fmt.Sprintf("ir: owning %s, which is shared: resolve it with Of first", sh.Type()))
	}
	b.ownWith(sh, nil)
}

// ownWith is own under the set of declarations an enclosing body declares;
// nil for a declaration owned on its own account, whose set is its own.
func (b *Build) ownWith(sh reflect.Value, own map[uintptr]bool) {
	p := sh.Pointer()
	rec := b.mine[p]
	if rec.owned {
		return
	}
	if _, frozen := b.frozenOf(sh); frozen {
		// A checked declaration the build has no shell of -- one the target
		// does not reach -- is nobody's to own.
		return
	}
	if rec.making {
		// Its lists are still the checked declaration's; copyOf queues it.
		return
	}
	b.enter()
	defer b.leave()
	rec.owned = true
	b.mine[p] = rec
	if own == nil {
		own = b.ownSet(sh)
	}
	b.fixStruct(sh.Elem(), false, true, own)
}

// ownSet is what the declaration sh is a shell of declares in its own text,
// by the checked declaration's address: the declarations Build.own copies with it.
func (b *Build) ownSet(sh reflect.Value) map[uintptr]bool {
	// Most declarations a build owns are parameters and variables with no
	// value written, which declare nothing: no set, which reads as empty.
	switch d := sh.Interface().(type) {
	case *Var:
		if d.Init == nil {
			return nil
		}
	case *Param:
		if d.Default == nil {
			return nil
		}
	case *Context:
		if d.Default == nil {
			return nil
		}
	}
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
		if c, ok := b.canon(k); ok {
			own[uintptr(c)] = true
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
		if out := b.fixPtr(slot, fresh, deep, own); out.Pointer() != slot.Pointer() && slot.CanSet() {
			slot.Set(out)
		}
	case reflect.Interface:
		if slot.IsNil() {
			return
		}
		e := slot.Elem()
		if e.Kind() != reflect.Pointer || e.IsNil() {
			return
		}
		if out := b.fixPtr(e, fresh, deep, own); out.Pointer() != e.Pointer() {
			slot.Set(out)
		}
	case reflect.Struct:
		if b.info(slot.Type()).ir {
			b.fixStruct(slot, fresh, deep, own)
		}
	case reflect.Slice:
		if slot.IsNil() || !b.holds(slot.Type().Elem()) {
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
		if !b.holds(kt) && !b.holds(vt) {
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

// fixPtr is fix for the non-nil pointer p, wherever it is held: the pointer
// the holder is to hold in its place, p itself where that is unchanged.
func (b *Build) fixPtr(p reflect.Value, fresh, deep bool, own map[uintptr]bool) reflect.Value {
	at := p.UnsafePointer()
	ti := b.info(p.Type().Elem())
	if out := b.fixTo(at, ti, fresh, deep, own); out != at {
		return reflect.NewAt(ti.t, out)
	}
	return p
}

// fixTo is fixPtr of the non-nil p, a pointer to a value of ti's type.
func (b *Build) fixTo(p unsafe.Pointer, ti *tinfo, fresh, deep bool, own map[uintptr]bool) unsafe.Pointer {
	if ti.typ {
		if deep {
			return unsafe.Pointer(b.typeOf((*Type)(p)))
		}
		return p
	}
	if !ti.copyable {
		return p
	}
	if ti.pkg {
		return unsafe.Pointer(b.pkgShell((*Package)(p)))
	}
	switch {
	case ti.node:
		if !deep {
			return p
		}
		if _, frozen := ti.frozenOf(p); frozen {
			nv := reflect.New(ti.t)
			nv.Elem().Set(reflect.NewAt(ti.t, p).Elem())
			np := nv.UnsafePointer()
			*(*bool)(unsafe.Add(np, ti.frozenAt)) = false
			b.fixAt(np, ti, true, true, own)
			return np
		}
		b.fixAt(p, ti, false, true, own)
		return p
	case ti.decl:
		sh, ok := b.shells[uintptr(p)]
		if !deep {
			if !ok {
				sh = b.of(reflect.NewAt(ti.t, p))
			}
			return sh.UnsafePointer()
		}
		// A reference in a body the build owns names the build's shell,
		// so a reader follows it without asking. What the body itself
		// declares -- a local, a lambda -- is owned with it.
		at := uintptr(p)
		if c, ok := b.canon(at); ok {
			at = uintptr(c)
		}
		if !ok {
			sh = b.of(reflect.NewAt(ti.t, p))
		}
		if own[at] {
			b.ownWith(sh, own)
		}
		return sh.UnsafePointer()
	default:
		if sh, ok := b.shells[uintptr(p)]; ok {
			return sh.UnsafePointer()
		}
		// What is neither a declaration nor a node -- a prop, a match
		// arm, a slot's content -- is copied with the struct that holds
		// it. One carrying a mark says for itself whether it is shared;
		// one without is shared exactly where its holder was just copied.
		has, frozen := ti.frozenOf(p)
		if _, mine := b.canon(uintptr(p)); mine || (has && !frozen) {
			b.fixAt(p, ti, false, deep, own)
			return p
		}
		if !has && !fresh {
			return p
		}
		nv := reflect.New(ti.t)
		nv.Elem().Set(reflect.NewAt(ti.t, p).Elem())
		np := nv.UnsafePointer()
		if ti.frozen != nil {
			*(*bool)(unsafe.Add(np, ti.frozenAt)) = false
		}
		b.shells[uintptr(p)] = nv
		b.mine[uintptr(np)] = ownCopy{of: p}
		b.fixAt(np, ti, true, deep, own)
		return np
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
	b.fixAt(sv.Addr().UnsafePointer(), b.info(sv.Type()), fresh, deep, own)
}

// fixAt is fixStruct of the struct of ti's type at p.
func (b *Build) fixAt(p unsafe.Pointer, ti *tinfo, fresh, deep bool, own map[uintptr]bool) {
	for i := range ti.steps {
		s := &ti.steps[i]
		at := unsafe.Add(p, s.off)
		switch s.kind {
		case fixDeclPkg:
			if q := (**Package)(at); *q != nil {
				*q = b.pkgShell(*q)
			}
		case fixOverrides:
			f := reflect.NewAt(s.t, at).Elem()
			if fresh && !f.IsNil() {
				b.fixOverrides(f, s.plan, deep, own)
			} else {
				b.fix(f, fresh, deep, own)
			}
		case fixList:
			if fresh {
				ownList(s.t, at)
			}
		case fixPointer:
			if q := (*unsafe.Pointer)(at); *q != nil {
				if out := b.fixTo(*q, b.elemInfo(s), fresh, deep, own); out != *q {
					*q = out
				}
			}
		case fixIface:
			b.fixHeld((*ifaceWords)(at), s.t, fresh, deep, own)
		case fixStructIn:
			b.fixAt(at, b.elemInfo(s), fresh, deep, own)
		case fixPointers:
			if fresh {
				ownList(s.t, at)
			}
			list := *(*[]unsafe.Pointer)(at)
			for j, q := range list {
				if q != nil {
					if out := b.fixTo(q, b.elemInfo(s), fresh, deep, own); out != q {
						list[j] = out
					}
				}
			}
		case fixIfaces:
			if fresh {
				ownList(s.t, at)
			}
			list := *(*[]ifaceWords)(at)
			for j := range list {
				b.fixHeld(&list[j], s.t.Elem(), fresh, deep, own)
			}
		case fixStructs:
			if fresh {
				ownList(s.t, at)
			}
			// The header is the same whatever a list holds; its length counts
			// elements of the size its own type has.
			list := *(*[]struct{})(at)
			base, elem := unsafe.Pointer(unsafe.SliceData(list)), b.elemInfo(s)
			for j := range len(list) {
				b.fixAt(unsafe.Add(base, uintptr(j)*elem.t.Size()), elem, fresh, deep, own)
			}
		case fixOther:
			b.fix(reflect.NewAt(s.t, at).Elem(), fresh, deep, own)
		}
	}
}

// ownList gives the slot at, of the slice type t, a list of its own.
func ownList(t reflect.Type, at unsafe.Pointer) {
	if l := reflect.NewAt(t, at).Elem(); !l.IsNil() {
		l.Set(cloneSlice(l))
	}
}

// fixOverrides has f, a fresh copy's map of per-target overrides, hold the
// build's own of its target's and nothing of another's.
func (b *Build) fixOverrides(f reflect.Value, kind fieldKind, deep bool, own map[uintptr]bool) {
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
}

// fixHeld is fix of the interface at x, of type t.
func (b *Build) fixHeld(x *ifaceWords, t reflect.Type, fresh, deep bool, own map[uintptr]bool) {
	if x.typ == nil {
		return
	}
	ti, ok := (*heldInfos.Load())[x.typ]
	if !ok {
		ti = b.noteHeld(x.typ, reflect.NewAt(t, unsafe.Pointer(x)).Elem().Elem().Type())
	}
	if ti == nil || x.data == nil {
		return
	}
	if out := b.fixTo(x.data, ti, fresh, deep, own); out != x.data {
		x.data = out
	}
}

// heldInfos is what an interface holding a pointer points at, by the
// interface's first word (typeRewriter.held), and nil for one holding
// anything else. Read and replaced as tinfos is.
var heldInfos atomic.Pointer[map[unsafe.Pointer]*tinfo]

func (b *Build) noteHeld(word unsafe.Pointer, t reflect.Type) *tinfo {
	var ti *tinfo
	if t.Kind() == reflect.Pointer {
		ti = b.info(t.Elem())
	}
	tinfoMu.Lock()
	defer tinfoMu.Unlock()
	next := maps.Clone(*heldInfos.Load())
	next[word] = ti
	heldInfos.Store(&next)
	return ti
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
							// Of a library package only what the target
							// reaches is the build's from the start; the
							// rest stays the checked declaration until
							// something names it.
							if sym, ok := e.Interface().(Symbol); ok && !e.IsNil() && !b.share[sym] && b.reach.Has(sym) {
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

// FreezeShared marks each of pkgs and every package it reaches as shared: each
// declaration and each statement and expression under one gets its Frozen
// mark, which is how Of tells a checked declaration from a build's and how a
// mutating walk tells it has reached something it may not write. A package is
// swept once; a build of a program whose library another build has swept
// sweeps only the program.
//
// The marks are writes to what is swept, so a package more than one check
// reads is swept before the second can reach it: a library cache checks share
// sweeps what a load froze as the load lets go of it, and a directory package
// before it is kept (the checker's libCache.sweep). newBuild sweeps the rest,
// the program and a library its check had to itself; it writes nothing into
// a declaration already marked, which another check or build may be reading. A caller that fingerprints the
// checked package around a build calls it first, so that the marks are not
// what the build changed.
func FreezeShared(pkgs ...*Package) {
	sweepMu.Lock()
	defer sweepMu.Unlock()
	s := &sweeper{seen: map[uintptr]bool{}, again: map[*Package]bool{}}
	// A target's package stays open to the checks after the one that loaded
	// it, which merge their overrides into it (libCache.freezeLoaded); what
	// one of them added since the last sweep is marked now. The check that
	// froze one added to it first, so it is swept once more.
	for p := range openPackages {
		s.again[p] = true
		if p.Frozen {
			delete(openPackages, p)
		}
	}
	for p := range s.again {
		s.walk(reflect.ValueOf(p))
	}
	for _, pkg := range pkgs {
		if pkg != nil && !pkg.Swept {
			s.walk(reflect.ValueOf(pkg))
		}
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
// One that was is not written: a build of another program may be reading it.
func (d *DeclInfo) markSwept() bool {
	self := uintptr(unsafe.Pointer(d))
	if d.SweptAt == self {
		return true
	}
	d.SweptAt = self
	return false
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
				if f := v.Elem().FieldByIndex(frozenIndex(t)); !f.Bool() {
					f.SetBool(true)
				}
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
	if !t.Any(func(c *Type) bool { return c.Decl.Raw != nil }) && t.Sig == nil {
		b.types[t] = t
		return t
	}
	nt := new(Type)
	*nt = *t
	b.types[t] = nt
	b.types[nt] = nt
	// By hand, for what a type holds: it is the most copied struct there is.
	if len(t.Elems) > 0 {
		nt.Elems = make([]*Type, len(t.Elems))
		for i, e := range t.Elems {
			nt.Elems[i] = b.typeOf(e)
		}
	}
	if t.Decl.Raw != nil {
		if v := reflect.ValueOf(t.Decl.Raw); v.Kind() == reflect.Pointer && !v.IsNil() {
			nt.Decl = RefTo(b.of(v).Interface().(Symbol))
		}
	}
	if t.Sig != nil {
		b.fix(reflect.ValueOf(&nt.Sig).Elem(), true, true, nil)
	}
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
		if declShared(x.Sym.Raw) {
			x.Sym = RefTo(b.of(reflect.ValueOf(x.Sym.Raw)).Interface().(Symbol))
		}
	case *Call:
		if declShared(x.Func.Raw) {
			x.Func = RefTo(b.of(reflect.ValueOf(x.Func.Raw)).Interface().(*Func))
		}
	case *NodeInst:
		if declShared(x.Component.Raw) {
			x.Component = RefTo(b.of(reflect.ValueOf(x.Component.Raw)).Interface().(*Component))
		}
	case *StructLit:
		if declShared(x.Def.Raw) {
			x.Def = RefTo(b.of(reflect.ValueOf(x.Def.Raw)).Interface().(*StructDef))
		}
	case *ContextRead:
		if declShared(x.Ref.Raw) {
			x.Ref = RefTo(b.of(reflect.ValueOf(x.Ref.Raw)).Interface().(*Context))
		}
	case *ContextProvider:
		if declShared(x.Ref.Raw) {
			x.Ref = RefTo(b.of(reflect.ValueOf(x.Ref.Raw)).Interface().(*Context))
		}
	case *Closure:
		if declShared(x.Func.Raw) {
			x.Func = RefTo(b.of(reflect.ValueOf(x.Func.Raw)).Interface().(*Func))
		}
	case *LocalVar:
		if declShared(x.Sym) {
			x.Sym = b.of(reflect.ValueOf(x.Sym)).Interface().(*Var)
		}
	}
}

// ResolveLists has each of pkg's declaration lists hold the build's own
// declarations: a pass that adds a checked declaration to one -- a library
// type the program came to need -- adds a reference, and what reads the list
// next reads the build's.
func ResolveLists(pkg *Package) {
	if pkg != nil && pkg.Build != nil {
		pkg.Build.resolveLists(pkg)
	}
}

// namesShared reports whether a reference edge of n names a checked
// declaration (resolveRefs).
func namesShared(n Node) bool {
	switch x := n.(type) {
	case *Ident:
		return declShared(x.Sym.Raw)
	case *Call:
		return declShared(x.Func.Raw)
	case *NodeInst:
		return declShared(x.Component.Raw)
	case *StructLit:
		return declShared(x.Def.Raw)
	case *ContextRead:
		return declShared(x.Ref.Raw)
	case *ContextProvider:
		return declShared(x.Ref.Raw)
	case *Closure:
		return declShared(x.Func.Raw)
	case *LocalVar:
		return declShared(x.Sym)
	}
	return false
}
