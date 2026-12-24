package ir

import (
	"iter"
	"maps"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/imports"
)

// isExportedName reports whether name refers to an exported identifier
// under the current export rule. Callers outside this package should use
// the IsExported method on the concrete decl instead — the rule may
// grow beyond a pure name check (e.g. visibility annotations) and
// callers should not bake the current rule into their own logic.
//
// Today: a name is unexported if any dotted segment begins with an
// underscore. "vbox" and "color.rgb" are exported; "_example_vbox",
// "_Test.assert", and "Foo._helper" are not.
func isExportedName(name string) bool {
	if name == "" {
		return false
	}
	for part := range strings.SplitSeq(name, ".") {
		if part == "" || part[0] == '_' {
			return false
		}
	}
	return true
}

// Package is the top-level IR for a checked .sngl package.
type Package struct {
	// Path is the package's global name -- "sngl:ui" for a library package --
	// and empty for a program's, whose declarations mean nothing outside a
	// build. A declaration's identity is this and its name (DeclInfo.Pkg).
	Path string `json:",omitempty"`
	// Library says the library wrote the package: a sngl: package, or what a
	// library plugin generated (gtk4's `gir:` widgets, a `c:` link). Its
	// declarations are the library's to vouch for -- a `#[c.native]` one names
	// a header the target's own preamble includes -- where a program's must
	// say so itself.
	Library bool `json:",omitempty"`
	Imports []*Import
	Structs []*StructDef
	// Aliases are the package's `struct Name = Type` declarations, which
	// name a constraint and declare no type.
	Aliases    []*Alias
	Enums      []*EnumDef
	Units      []*UnitDef
	Consts     []*Var
	Vars       []*Var
	Funcs      []*Func
	Components []*Component
	// Macros are the package's `func X(...) Macro` declarations. A macro is
	// not a function — it is written as a `#[...]` mark and never called — so
	// it is kept here rather than bound in scope. The declaration is what says
	// a macro exists, what arguments it takes and what it does; the compiler
	// adds only an implementation for the ones it implements.
	Macros  []*Func
	Outputs []*Output
	// BuildConsts are the consts only a build reads: on a target that unrolls
	// its views one document at a time, a const a view loop walks is a value
	// that loop is unrolled against, and no backend declares it.
	BuildConsts []*Var `json:",omitempty"`
	// RootComponent is the component a test harness isolated as the whole
	// program, having cleared the body and the windows around it. Empty for
	// every ordinary build, where a window is the root and a component is
	// only ever a component.
	RootComponent string `json:",omitempty"`
	// Reached is what the declarations the program reaches said a build
	// needs, noted before any of them is inlined (NoteReachedMarks).
	Reached ReachedMarks `json:",omitzero"`
	// CCalls is how a Go build calls a C declaration: the Go language's `cgo`
	// option. The build sets it on its copy, and lowering and the Go emitter
	// read it there.
	CCalls   CCalls `json:",omitempty"`
	Contexts []*Context
	// Symbols is the scope chain the package's names resolve through, an
	// index over declarations a dump writes where they stand.
	Symbols *SymbolTable `json:"-"`
	Overlay Overlay      `json:"-"`
	// Targets are the overrides the library packages a check loaded declare
	// of declarations they do not own -- a target package's of sngl:ui --
	// as the check found them. Each package owns its overrides, so a build
	// installs these on its copy beside the program's own (InstallOverlay).
	Targets Overlay `json:"-"`
	// Overridden is each declaration of a build's package (BuildOf) that
	// carries an override for the target OverriddenFor names, in the order
	// the copy was made. Specialization swaps these and asks no symbol table.
	Overridden    []Symbol `json:"-"`
	OverriddenFor string   `json:"-"`
	// Frozen says the check that loaded the package has ended (Freeze).
	Frozen bool `json:"-"`
	// Swept says a shared build has marked everything under the package
	// frozen (newBuild).
	Swept bool `json:"-"`
	// Build is the shared build this package is the working copy of, nil for
	// a checked package and for a clone (newBuild, Of).
	Build *Build `json:"-"`
	// Origin is where a package the program reads by path came from: the
	// program's own, a directory import, a fetched one. Nil for a library
	// package and a native scheme's shell. A build-time function asks it who
	// is reaching the host, and what code a stored answer depends on.
	Origin *PackageOrigin `json:"-"`
	// ReadBeside reads a file of the package's directory or below it, by its
	// path from there: what a node of the package names is found by it. Nil for
	// a package of no directory.
	ReadBeside func(name string) ([]byte, error) `json:"-"`
	// Schemes are the import schemes the package declares with gen.scheme,
	// taken out of its body where they were written. An importer reaches
	// them, and everything its imports reach, through Imports.
	Schemes []*Scheme `json:"-"`
	// CLinks are the C headers and flags the package's `c.link` directives
	// name: what a cgo preamble includes and links for the `#[c.native]`
	// declarations beside them.
	CLinks []*CLink `json:",omitempty"`

	// Body is what the package itself renders: visual nodes written at the top
	// level, outside any component or window. The package is then a state
	// owner like the other two -- Vars is the state this body reads, the way
	// Component.Vars is for Component.Body.
	//
	// Nothing fills it yet. It exists so the owners are three of a kind before
	// the syntax that populates it lands, because every consumer that asks
	// "which declarations own state" has to be able to name the package
	// without a special case (#135).
	Body []Stmt `json:",omitempty"`

	// FamilyKinds records the segmented trees whose members
	// this package declares or imports. The lowering pass for a tree gates on
	// it: an import of sngl:ui/draw is neither necessary (a package may declare
	// its own shapes) nor sufficient (inlining flattens a canvas out of the
	// package that imported it), so the declarations are the only honest
	// signal.
	FamilyKinds map[*Component]bool `json:"-"`

	// LiftedCaptures records, for every lifted closure Func produced by
	// NoLambda, the mapping from each captured Symbol to the synthesized
	// state-struct field name that aliases it. NoReactivity reads this
	// map to resolve `*state.fieldName` mutation sites back to the
	// underlying captured Var. Empty map (not nil) when no lifts have
	// happened.
	LiftedCaptures map[*Func]map[Symbol]string

	// LoweredIDs is each node id a lowering pass made up, for a node the
	// program gave none, and the component the node is of (LoweredID).
	LoweredIDs map[string]string `json:"-"`

	// AddressedVars records every Var whose address is taken anywhere in the
	// package — by user code via `&v`, or by NoLambda's lifter when emitting
	// mutable-capture init. NoRef reads this set to decide which Vars to box.
	AddressedVars map[*Var]bool
	// RuntimeInstances is each component the inliner met an instantiation of
	// it could not flatten -- one inside reactive control flow, or in a
	// recursive cycle -- so instances of it are built while the program runs
	// (RuntimeInstance, MarkRuntimeInstance).
	//
	// Recorded by the pass that made the decision, because nothing downstream
	// can retell it: a component stays on Package.Components for several
	// reasons, and "still declared" is not the same question as "instantiated
	// at run time". Answering the first for the second gave a factory to every
	// component the page renders as markup.
	//
	// Held by the build's package rather than written on the component: it is
	// a fact about the program, and a library component reads the same for
	// every program that reaches it.
	RuntimeInstances map[*Component]bool `json:"-"`
	// MutatedVars records every Var that is written after it is bound --
	// assigned to, assigned through (a field or an element of it), had its
	// address taken, or handed to a call that writes through its argument.
	//
	// What reads it is a backend with value semantics to preserve: Kotlin
	// copies a struct on binding so a mutation cannot reach whoever else holds
	// it, and a binding nothing writes needs no copy. Conservative by
	// construction -- anything that might write marks it -- because a missing
	// copy aliases two names and a spurious one only costs a shallow clone.
	//
	// Filled in lowering, like AddressedVars, and late: a pass that rewrites a
	// body can introduce an assignment, and an answer computed before that
	// would be stale.
	MutatedVars map[*Var]bool

	// AsyncKickers is populated by the NoAsyncReactive lowering pass. Each
	// entry records a synthetic async kicker func and the original computed
	// name it fires on behalf of. Tasks 8b and 8c use this to wire kickers
	// to reactivity deps and startup calls.
	// Nil (not set) when NoAsyncReactive has not run or found no candidates.
	AsyncKickers []AsyncKickerEntry

	// PointsTo holds funcvar points-to analysis results from
	// analyzePointsTo. Nil before that pass runs; populated afterward.
	PointsTo *PointsToInfo

	// MergeStructs lists struct types that need a generated __merge_<Struct>
	// runtime function, recorded by the flatten_struct_spread lowering pass
	// when it rewrites an opaque (non-literal) spread. Deduped by *StructDef.
	MergeStructs []*StructDef
	// PlacesInstances says a handler of the package builds an instance again
	// where it stood, and so reads its place (InstancePlacesRead).
	PlacesInstances bool `json:",omitempty"`
	// MergeSets lists the fields a generated __set_<Struct>_<field> writes:
	// a field written after a spread the build cannot read, which the merge
	// would skip where it holds its zero. Deduped.
	MergeSets []MergeSet

	// SourcePath is the absolute path of the .sngl fixture this package was
	// built from. Set by the CLI test driver so the headless (`none`) test
	// runner can resolve sibling `<fixture>.snapshots/<name>.sngl` goldens
	// for t.snapshot(). Empty when the package was built from merged input or
	// in contexts where no single source file applies.
	SourcePath string

	// UsesI18n, UsesAlert, UsesConfirm, and UsesErrorHandling are stamped by the
	// passStampUsage lowering pass (always-on, runs last) so codegen reads a
	// field instead of re-walking the whole package. They reflect the
	// fully-lowered IR for the active target — i18n in particular must be
	// computed post-inlining, which the final-pass timing guarantees. Zero
	// values (all false) hold until lowering runs; every codegen path lowers
	// before generating, so readers never observe the unstamped state.
	UsesI18n          bool
	UsesAlert         bool
	UsesConfirm       bool
	UsesErrorHandling bool
	// NoTernary says lowering hoisted every ternary into statements, for a
	// target that writes none, so nothing after it may put one back: the
	// fold after lowering inlines no body still holding one.
	NoTernary bool `json:",omitempty"`
	// Teardown is the handler a platform calls when the program is going away,
	// or nil where no effect declared an @unmount. Nothing guarantees it runs
	// -- a killed process and a closed tab both skip it -- so what belongs in
	// it is what a healthy exit should release and never what correctness
	// depends on. An entry point calls what is here rather than looking a name
	// up, because whether there is anything to call is the lowering's answer.
	Teardown *Func `json:"-"`
	// Releases are the releases lowering synthesized for the types owned by
	// what they hold, by releaseKey (ReleaseFor).
	Releases map[string]*Func `json:"-"`

	// Mounts are the settle handlers the effect lowering appended to the
	// owner's body, in the order the program placed the brackets. The body
	// statement is what most targets run; a target whose body is not
	// executable -- a RenderModel, whose body became a pure View -- drops it,
	// and calls these where its model is built instead. Recorded for the same
	// reason Teardown is: whether there is anything to call, and what it is
	// called, are the lowering's answers and not a name to look up.
	Mounts []*Func `json:"-"`

	// PropReports are the effects reporting writes to what reads a
	// component's prop, by the prop's parameter: written by the effect
	// lowering while the prop is a parameter nothing writes, and read by
	// passComponentProps, whose setter is the one write it gets.
	PropReports map[*Param][]PropReport `json:"-"`

	// HeldProps are the two-way props a composable reads live from its
	// caller, a parameter being stale until the next composition.
	HeldProps map[*Param]bool `json:"-"`

	// RecordPicks are the calls in a test that fire an event on a record a
	// node's data slot holds -- `c.main.menu[1].children[2].select()`, an
	// entry of a window's menu -- by the path each was written with: noted by
	// passTestReach as it answers the path with the records the call site
	// wrote, and read by the inliner, which presses what the node draws for
	// the record where it draws something (lower.NameRecordPresses).
	RecordPicks map[*Call]*RecordPick `json:"-"`

	// PastInstances are the generics passMonomorphize made as many copies of
	// as it makes of one, a polymorphic recursion, and kept the original of
	// for every binding past them, which no later copying may grow again.
	// Kept here rather than on the function, which may be the library's,
	// shared by every build and frozen.
	PastInstances map[*Func]bool `json:"-"`

	// Run is the build's function for the target's `@run` handler: it takes
	// the command line and the host's `run`, and the host's own entry point
	// calls it before anything the program renders exists. Nil where the
	// program wrote none, and the host starts as it always has.
	Run *Func `json:"-"`
	// Entries are the target's functions the generated entry calls
	// (Func.GenEntry), as the build promoted them: a generator finds one by
	// its name (Entry).
	Entries []*Func `json:"-"`
	// Exports are the functions the generated Go package exports for its
	// importer to call, each named as it is exported (DeclInfo.GoExport).
	Exports []*Func `json:"-"`
	// GoTypes is the name a Go build settled for the type it emits a
	// declaration as, by the declaration's. One it does not hold is emitted
	// under its own name capitalized. It is the build's to write, a library's
	// declaration being shared by every one.
	GoTypes map[string]string `json:"-"`
	// RunPos is where the handler Run was made from is written, which a host
	// names when the handler calls `run` a second time.
	RunPos ast.Pos `json:"-"`
}

// RecordPick is the path a test reached a record by: the select naming the
// node, the data slot read at each level and the index into it.
type RecordPick struct {
	Root  *Select
	Slots []string
	Idx   []Expr
	Event string
}

// PropReport is one effect a prop's setter marks written and settles.
type PropReport struct {
	Dirty  *Var
	Settle *Func
}

// RootMounts are the first settles of the brackets written at the root of a
// file: the calls the effect lowering appended to the package body. A target
// that emits its windows from the package body and drops the rest of it --
// fyne and gtk4 -- runs these once its entry window's widgets exist, which is
// where the body would have run them.
func (p *Package) RootMounts() []Stmt {
	if p == nil || len(p.Mounts) == 0 {
		return nil
	}
	var out []Stmt
	for _, st := range p.Body {
		cs, ok := st.(*CallStmt)
		if ok && cs.Call != nil && slices.Contains(p.Mounts, cs.Call.Func.In(p)) {
			out = append(out, st)
		}
	}
	return out
}

// EntryPoints are the handlers a platform calls from its own scaffolding
// rather than from anything in the IR: the teardown, the store's settle, the
// `@run` function and the effect mounts. Each is recorded rather than named because whether it
// exists and what it is called are the lowering's answers -- which is exactly
// what makes them invisible to any walk that follows calls, the tree-shaker
// included.
//
// Nil entries are skipped, so a caller may walk the result without guarding.
func (p *Package) EntryPoints() []*Func {
	if p == nil {
		return nil
	}
	out := make([]*Func, 0, 2+len(p.Mounts))
	for _, fn := range slices.Concat([]*Func{p.Teardown, p.Run}, p.Mounts, p.Entries, p.Exports) {
		if fn != nil {
			out = append(out, fn)
		}
	}
	return out
}

// Entry is the function named name among those the generated entry calls
// (Entries), or nil.
func (p *Package) Entry(name string) *Func {
	for _, fn := range p.Entries {
		if fn.Name == name {
			return fn
		}
	}
	return nil
}

// AsyncKickerEntry records one async-reactive kicker produced by NoAsyncReactive.
type AsyncKickerEntry struct {
	Func         *Func    // the $compute_X kicker func (async, void)
	OrigComputed string   // name of the original computed func (e.g. "greeting")
	StateVarName string   // name of the synthetic state var (e.g. "__async_greeting")
	Deps         []string // sorted names of reactive state vars whose mutation should re-fire the kicker
}

// RootDecl returns the component RootComponent names, or nil for every
// ordinary build.
func (p *Package) RootDecl() *Component {
	if p == nil || p.RootComponent == "" {
		return nil
	}
	for _, c := range p.Components {
		if c != nil && c.Name == p.RootComponent {
			return c
		}
	}
	return nil
}

// IsProgram reports whether the package is something to build rather than a
// library to import: whether its body renders a node. The package body is the
// application's view, and every node written there is a member of `root` -- a
// window, a root component's instance, a generated family's host -- so a
// package whose body renders nothing has nothing to show, and one whose only
// root component nobody instantiates renders nothing either.
func (p *Package) IsProgram() bool {
	return p != nil && Renders(p.Body)
}

// Renders reports whether body renders a node.
func Renders(body []Stmt) bool {
	found := false
	_ = WalkStmts(body, func(s Stmt) error {
		if _, ok := s.(*NodeInst); ok {
			found = true
			return SkipAll
		}
		return nil
	})
	return found
}

// usesFamilyRole reports whether a member of the tree carrying kind reaches this
// package. Matched on the mark rather than on a name, because a tree is its
// declaration: a program's own `struct shape` is not the one sngl:ui/draw
// paints, and carries no mark saying it is.
func (p *Package) usesFamilyRole(kind BuiltinKind) bool {
	if p == nil {
		return false
	}
	for f := range p.FamilyKinds {
		if isFamilyRole(f, kind) {
			return true
		}
	}
	return false
}

// NoteFamilyKind records that a member of a family reaches this package.
func (p *Package) NoteFamilyKind(f *Component) {
	if p == nil || f == nil {
		return
	}
	if p.FamilyKinds == nil {
		p.FamilyKinds = map[*Component]bool{}
	}
	p.FamilyKinds[f] = true
}

// ValueProps ranges over c's props but for its events, in declaration order:
// what a call site gives a value and a body reads.
func (c *Component) ValueProps() iter.Seq[*Prop] { return c.propsThat(false) }

// Events ranges over c's props a caller may hand a handler or leave out
// (Prop.IsEvent), in declaration order.
func (c *Component) Events() iter.Seq[*Prop] { return c.propsThat(true) }

// HasEvents reports whether c declares an event.
func (c *Component) HasEvents() bool {
	return c != nil && slices.ContainsFunc(c.Props, (*Prop).IsEvent)
}

// HasValueProps reports whether c declares a prop that is no event.
func (c *Component) HasValueProps() bool {
	return c != nil && slices.ContainsFunc(c.Props, func(p *Prop) bool { return !p.IsEvent() })
}

func (c *Component) propsThat(event bool) iter.Seq[*Prop] {
	return func(yield func(*Prop) bool) {
		for _, p := range c.Props {
			if p.IsEvent() == event && !yield(p) {
				return
			}
		}
	}
}

// PropNamed is c's prop declared with that name, or nil; an event is
// EventNamed's to find. A wildcard prop
// (Prop.Wildcard) is found by its own name only; the names its pattern
// accepts are the caller's to match. Nil-safe on the receiver.
func (c *Component) PropNamed(name string) *Prop {
	if c == nil {
		return nil
	}
	for _, p := range c.Props {
		if p != nil && p.Name == name && !p.IsEvent() {
			return p
		}
	}
	return nil
}

// DataSlotOf is the data slot p is the list of (SlotDecl.Values), or nil.
func (c *Component) DataSlotOf(p *Prop) *SlotDecl {
	for _, s := range c.Slots {
		if s.Values != nil && s.Values == p {
			return s
		}
	}
	return nil
}

// ContentSlot is the rest slot a data component declares for content -- what
// its call site writes in it, which the container renders where it inserts
// `r.content` -- or nil.
func (c *Component) ContentSlot() *SlotDecl {
	if c == nil || !c.Data {
		return nil
	}
	for _, s := range c.Slots {
		if s.Rest && s.Values == nil {
			return s
		}
	}
	return nil
}

// EventNamed is the event c declares by name, nil where it declares none.
func (c *Component) EventNamed(name string) *Prop {
	if c == nil {
		return nil
	}
	for _, e := range c.Props {
		if e.Name == name && e.IsEvent() {
			return e
		}
	}
	return nil
}

// IsDataMember reports whether c is a data component (Component.Data): a
// record of its props, never rendered.
func IsDataMember(c *Component) bool {
	return c != nil && c.Data
}

// IsFamilyValue reports whether a handle to c, a member of a family, is a
// value of the family: a record of the props the family declares, read off
// whichever member it holds. A member declaring the family's props is one;
// a member of a family with props that declares none of them composes
// members rather than being one -- `component extras { nav.page… nav.page…
// }` -- and there is no one value for it to be. Composition itself is not the
// question: a member declaring the props may compose others too, and either
// kind is inlined where its family's members are collected.
func IsFamilyValue(c *Component) bool {
	if c == nil || c.Family.Raw == nil {
		return false
	}
	if !c.Family.Raw.HasValueProps() {
		return true
	}
	for fp := range c.Family.Raw.ValueProps() {
		for p := range c.ValueProps() {
			if p.Name == fp.Name {
				return true
			}
		}
	}
	return false
}

// IsFamily reports whether c declares a family: a component that is itself a
// member of `build.family`. The family of families is the one declaration that
// is a member of itself, which is what its #[builtin("familyOfFamilies")] mark says.
func (c *Component) IsFamily() bool {
	return c != nil && c.Family.Raw != nil && c.Family.Raw.Builtin == BuiltinFamilyOfFamilies
}

// isFamilyRole reports whether f is the family carrying kind. The roles a phase
// asks after are marked on their declarations (#[marks.builtin]), so nothing
// here spells a package and a name: a family renamed or moved keeps its role,
// and a program declaring a `shape` family of its own does not acquire one.
func isFamilyRole(f *Component, kind BuiltinKind) bool {
	return f.IsFamily() && f.Builtin == kind
}

// IsShapeFamily reports whether f is the drawing family.
func IsShapeFamily(f *Component) bool { return isFamilyRole(f, BuiltinFamilyShape) }

// IsSpanFamily reports whether f is the inline rich-text family.
func IsSpanFamily(f *Component) bool { return isFamilyRole(f, BuiltinFamilySpan) }

// IsImageSourceFamily reports whether f is the family an image's source belongs to.
func IsImageSourceFamily(f *Component) bool { return isFamilyRole(f, BuiltinFamilyImageSource) }

// IsRootFamily reports whether f is the family a package body accepts.
func IsRootFamily(f *Component) bool { return isFamilyRole(f, BuiltinFamilyRoot) }

// IsSurfaceFamily reports whether f is the family a host shows: a window's,
// and that of a component rendering windows.
func IsSurfaceFamily(f *Component) bool { return isFamilyRole(f, BuiltinFamilySurface) }

// IsProgramFamily reports whether f is the family an artifact holds.
func IsProgramFamily(f *Component) bool { return isFamilyRole(f, BuiltinFamilyProgram) }

// FamilyArgs is what a member's type, at the type arguments it carries, hands
// its family's type parameters: `page[Pkg, Meta]` is a `_page[Meta]`. A
// member written bare is its defaults, as a struct type is.
func FamilyArgs(m *Component, args []*Type) []*Type {
	if m == nil || len(m.FamilyTypeArgs) == 0 {
		return nil
	}
	bindings := map[string]*Type{}
	for i, tp := range m.TypeParams {
		switch {
		case i < len(args):
			bindings[tp.Name] = args[i]
		case tp.Default != nil:
			bindings[tp.Name] = tp.Default
		}
	}
	out := make([]*Type, len(m.FamilyTypeArgs))
	for i, a := range m.FamilyTypeArgs {
		out[i] = a.Substitute(bindings)
	}
	return out
}

// TypeFamily is the family t names in a return position or a slot, as v
// holds it, or nil.
func TypeFamily(v View, t *Type) *Component {
	if t == nil || t.Kind != TypeComponent {
		return nil
	}
	if f, ok := t.Decl.In(v).(*Component); ok && (f.IsFamily() || f.Data) {
		return f
	}
	return nil
}

// UsesDrawShapes reports whether a member of the drawing tree reaches p.
func (p *Package) UsesDrawShapes() bool { return p.usesFamilyRole(BuiltinFamilyShape) }

// Import records a resolved import.
type Import struct {
	// Frozen says the checked package holds it, shared by every build
	// (FreezeShared). A build's copy is not.
	Frozen  bool `json:"-"`
	AST     *ast.Import
	Path    string // local import path (e.g., "widgets", "go:net/http")
	Alias   string // effective namespace name
	Replace string // replacement URL (RHS of =>), empty if not a replace
	// Pkg is the resolved SNGL package, nil for a native one. Another
	// package, which a dump of this one names by Path rather than writing.
	Pkg    *Package      `json:"-"`
	Native *NativeImport // non-nil for scheme imports
}

// PackageOrigin is where a package came from.
type PackageOrigin struct {
	// Dir is a directory package's path from the import root, "." for the
	// program's own; it may climb above the root (`../docui`).
	Dir string
	// URI is a fetched package's import, scheme and all.
	URI string
	// Docs are the package's parsed files: what its code is, for a digest of
	// it. Shared, never cloned -- an AST is not edited after it is parsed.
	Docs []*ast.Document
}

// Scheme is an import scheme a package declares: `gen.scheme(name=…,
// @generate(out, importPath) { … })`. Its handler runs in the interpreter when
// a check meets `<name>:<path>`, and what it writes is the package the import
// resolves to.
type Scheme struct {
	Name string
	// Pos is where the gen.scheme is written.
	Pos ast.Pos
	// Handler is the checked @generate handler, and Pkg the checked package
	// it runs in: what the interpreter is built over.
	Handler *Func
	Pkg     *Package
	// Library says the scheme ships in the sngl: tree, compiled into the
	// binary the user chose to run, so its host calls are trusted.
	Library bool
}

// CLink is one `c.link` directive: a header a cgo preamble includes, and the
// compiler and linker flags it needs.
type CLink struct {
	// Include is the header as written between the quotes or brackets of an
	// #include; System says brackets.
	Include string
	System  bool
	CFlags  []string
	LDFlags []string
	// PkgConfig are the packages pkg-config gives the flags of.
	PkgConfig []string `json:",omitempty"`
	// Library is the shared library the header declares, as a linker names
	// it (`gtk-4`): what a language loading C at run time opens.
	Library string `json:",omitempty"`
	// Sources are the C files the link ships, read where it was checked,
	// which each language compiles into the program.
	Sources []CSource `json:",omitempty"`
}

// CSource is a C file a c.link ships: its name, which is the file's own
// without the directory it sat in, since a header beside it is included by
// that name, and what it holds.
// KtSource is a Kotlin file a declaration carries: its name as the mark
// wrote it, relative to the package, and its text. The text's `package` line
// says where a build places it.
type KtSource struct {
	Path string
	// Key is the file's place in the project, the package's path joined to
	// Path, or a library file's -- what tells two packages' `impl.kt` apart.
	Key  string
	Text string `json:"-"`
}

type CSource struct {
	Name string
	// Path is the file as the c.link names it, relative to the file the
	// link is written in: what a wrapper package beside it includes it by
	// (sngl tool cgogen).
	Path string `json:",omitempty"`
	Text string `json:"-"`
}

// ReachedCLinks is every c.link pkg and the packages it imports carry, each
// once, in the order an import first reaches it.
func ReachedCLinks(pkg *Package) []*CLink { return ReachedCLinksExcept(pkg, nil) }

// ReachedCLinksExcept is ReachedCLinks without the links of each package
// skip reports, whose imports are still walked: a Go program's package
// whose C a wrapper package calls, which links it in its own build.
func ReachedCLinksExcept(pkg *Package, skip func(*Package) bool) []*CLink {
	var out []*CLink
	seen := map[*Package]bool{}
	var walk func(p *Package)
	walk = func(p *Package) {
		if p == nil || seen[p] {
			return
		}
		seen[p] = true
		// A platform's package is linked for what the build calls of it
		// (CalledCLinks), never for being imported: a program imports each
		// platform whose host it writes, and one it wrote a `gtk4.app` for
		// linked everything gtk4's package can -- libcurl for an image it
		// never fetched -- and, built for another platform, that one's
		// headers. A library package that imports one -- a `gir:` import's,
		// declaring classes beside the platform's -- is asking for its headers.
		if p != pkg && !pkg.Library && TargetNodeOf(p, BuiltinFamilyPlatform) != nil {
			return
		}
		if skip == nil || !skip(p) {
			out = append(out, p.CLinks...)
		}
		for _, imp := range p.Imports {
			walk(imp.Pkg)
		}
	}
	walk(pkg)
	return out
}

// CalledCLinks are the c.links of pkg and its imports (ReachedCLinks), and of
// each package whose C its code calls, among them a platform's own, whose
// runtime the protocol calls call: a program imports none of its target's
// packages, and what it calls of them is what placement wrote.
func CalledCLinks(pkg *Package) []*CLink { return CalledCLinksExcept(pkg, nil) }

// CalledCLinksExcept is CalledCLinks without the links of each package skip
// reports (ReachedCLinksExcept).
func CalledCLinksExcept(pkg *Package, skip func(*Package) bool) []*CLink {
	out := ReachedCLinksExcept(pkg, skip)
	// A package's links are asked for once, not once per call into it: a gtk4
	// build calls its platform's C thousands of times, and each answer is a
	// walk of the package's imports (design/performance.md).
	var asked map[*Package]bool
	add := func(p *Package) {
		if asked[p] {
			return
		}
		if asked == nil {
			asked = map[*Package]bool{}
		}
		asked[p] = true
		for _, l := range ReachedCLinksExcept(p, skip) {
			if !slices.Contains(out, l) {
				out = append(out, l)
			}
		}
	}
	_ = Walk(pkg, func(n Node) error {
		switch x := n.(type) {
		case *Call:
			if x.Func.In(pkg) != nil && x.Func.In(pkg).Foreign.Path == CPath {
				add(x.Func.In(pkg).Pkg)
			}
		case *CConvert:
			if x.Via.In(pkg) != nil {
				add(x.Via.In(pkg).Pkg)
			}
		}
		return nil
	})
	return out
}

// TargetPackages is each package the target overrides pkg installs call
// into: the platform's and language's packages as the program's check loaded
// them, which the program imports none of. A target is loaded under the
// program's options -- gtk4's cgo -- so it is this load, not the library's
// own, whose declarations the program's code calls.
func TargetPackages(pkg *Package) []*Package {
	var out []*Package
	for sym, o := range pkg.Targets.Overrides {
		if b := pkg.Build; b != nil && b.share[sym] {
			// As a clone's overlay drops the override of a declaration the
			// target does not reach.
			continue
		}
		for i, ovs := range []map[string]Override{o.Platform, o.Language} {
			for key, ov := range ovs {
				// A build reads the checked package's overlay, which holds
				// every target's override; only its own target's is in it.
				if b := pkg.Build; b != nil && key != [2]string{b.only.platform, b.only.language}[i] {
					continue
				}
				for _, st := range ov.Stmts {
					_ = Walk(st, func(n Node) error {
						if c, ok := n.(*Call); ok && c.Func.In(pkg) != nil && c.Func.In(pkg).Pkg != nil && !slices.Contains(out, c.Func.In(pkg).Pkg) {
							out = append(out, c.Func.In(pkg).Pkg)
						}
						return nil
					})
				}
			}
		}
	}
	if pkg.Build != nil {
		// The overlay is the checked package's, shared; a build reads the
		// packages it names as its own, whose lists hold its shells.
		for i, p := range out {
			out[i] = pkg.Build.pkgShell(p)
		}
		out = slices.Compact(out)
	}
	slices.SortFunc(out, func(a, b *Package) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// ReachedCCallbacks is the type of each callback a C function pkg, a package
// it imports or a target package of it (TargetPackages) declares takes, each
// type once, in the order an import first reaches it: what a translator
// writes a dispatcher for. A function skip reports is left out: one a Go
// wrapper calls, whose package holds its dispatchers.
func ReachedCCallbacks(pkg *Package, skip func(*Func) bool) []*FuncSig {
	var out []*FuncSig
	reachedCFuncs(pkg, skip, func(fn *Func) {
		if !slices.ContainsFunc(fn.Params, func(p *Param) bool { return p.CContext }) {
			return
		}
		for _, p := range fn.Params {
			if t := p.Type; !p.CContext && t != nil && t.Kind == TypeFunc && t.Sig != nil &&
				!slices.ContainsFunc(out, func(s *FuncSig) bool { return FuncOf(s.Params, s.Return).Equal(t) }) {
				out = append(out, t.Sig)
			}
		}
	})
	return out
}

// ReachesCHeld reports whether a C function ReachedCCallbacks would look at
// takes or answers a value C holds (sngl:language/c's held), which a translator
// registers as it registers a callback's closure.
func ReachesCHeld(pkg *Package, skip func(*Func) bool) bool {
	held := false
	reachedCFuncs(pkg, skip, func(fn *Func) {
		held = held || fn.ReturnCAlias.IsCHeld() || slices.ContainsFunc(fn.Params, func(p *Param) bool { return p.CAlias.IsCHeld() })
	})
	return held
}

// reachedCFuncs calls each with every C function, conversions aside, that
// pkg, a package it imports or a target package of it declares, and skip
// does not report.
func reachedCFuncs(pkg *Package, skip func(*Func) bool, each func(*Func)) {
	seen := map[*Package]bool{}
	var walk func(p *Package)
	walk = func(p *Package) {
		if p == nil || seen[p] {
			return
		}
		seen[p] = true
		for _, fn := range p.Funcs {
			if fn.Foreign.Path != CPath || fn.IsCCast() || skip != nil && skip(fn) {
				continue
			}
			each(fn)
		}
		for _, imp := range p.Imports {
			walk(imp.Pkg)
		}
	}
	walk(pkg)
	for _, p := range TargetPackages(pkg) {
		walk(p)
	}
}

func (i *Import) SymName() string { return i.Alias }
func (i *Import) SymType() *Type  { return nil }

// NativeImport holds declarations from a scheme import (go:, ts://, etc.).
type NativeImport struct {
	ImportPath string
	Structs    []*StructDef
	Enums      []*EnumDef
	Funcs      []*Func
	Vars       []*Var
	// BindRefusal is the first export gomobile bind would fail on, a Go
	// package's; empty when the package binds, which is what lets Kotlin on
	// android implement its interfaces.
	BindRefusal string `json:",omitempty"`
}

// Bindable reports whether gomobile bind accepts the package.
func (n *NativeImport) Bindable() bool { return n.BindRefusal == "" }

// NativeDeclRef names a foreign declaration the way an encoded value does:
// the scheme it was imported under, the package that declares it, and its name
// there. That triple is what a runtime can say about a value — Go's
// reflect.Type gives the last two — and what a scheme importer keys its
// declarations by.
type NativeDeclRef struct{ Scheme, Path, Name string }

// NativeDecls indexes every foreign declaration a package graph imported, so a
// value that names one can be given the declaration rather than a name to
// match against. A ref that is absent names a type this program never imported
// — not an error, only the absence of a declaration.
type NativeDecls map[NativeDeclRef]Symbol

// IndexNativeDecls builds that index over p and the packages it imports.
func IndexNativeDecls(p *Package) NativeDecls {
	out := NativeDecls{}
	seen := map[*Package]bool{}
	var walk func(*Package)
	walk = func(p *Package) {
		if p == nil || seen[p] {
			return
		}
		seen[p] = true
		for _, imp := range p.Imports {
			walk(imp.Pkg)
			if imp.Native == nil {
				continue
			}
			scheme, _ := imports.ParseScheme(imp.Path)
			if scheme == "" {
				continue
			}
			for _, sd := range imp.Native.Structs {
				out[NativeDeclRef{scheme, imp.Native.ImportPath, sd.Name}] = sd
			}
			for _, ed := range imp.Native.Enums {
				out[NativeDeclRef{scheme, imp.Native.ImportPath, ed.Name}] = ed
			}
		}
	}
	walk(p)
	return out
}

// DeclInfo is what every declaration carries whatever it declares -- a func,
// a component, a struct, an enum, a unit or a var: the name it is declared
// under, the package that declared it, its doc comment, and what the marks
// written on it said. Embedded, so `fn.Name` and `sd.Pkg` read as before.
type DeclInfo struct {
	// Name is the declared name; empty for a lambda and an event handler.
	Name string
	// Pkg is the package that declared it. Its Path is what makes a
	// declaration's identity global -- the embedded library's "sngl:ui",
	// "sngl:builtin", "sngl:ui/draw" -- and is empty for a program's own,
	// whose names are only meaningful relative to a build; PkgPath reads it.
	// That path and Name are a named type's identity (sameDecl), and a mark
	// is bound to the declaration it was written from by the pair.
	//
	// Not encoded: the package holds the declaration back.
	Pkg *Package `json:"-"`
	// Frozen says the check that declared it has ended (Freeze). A copy is not.
	Frozen bool `json:"-"`
	// SweptAt is this DeclInfo's own address once a shared build has marked
	// the declaration and everything under it frozen (FreezeShared), which
	// Freeze alone does not: it marks the declarations a package lists and
	// nothing they own. An address rather than a flag because a declaration
	// is copied as a struct here and there -- a method bound at its
	// receiver's types -- and a copy must not claim the sweep was under it.
	SweptAt uintptr `json:"-"`
	// Doc is the doc comment of a declaration a scheme imported; a SNGL
	// declaration's own is read off its AST.
	Doc string `json:",omitempty"`
	// Builtin is the #[builtin] mark: which compiler construct the
	// declaration dispatches to -- a scalar or generic constructor on a struct,
	// a node kind or family on a component, a constant the compiler supplies
	// (null, the build's platform) on a var. BuiltinNone otherwise.
	Builtin BuiltinKind `json:",omitempty"`
	// Intrinsic is the #[intrinsic] id. On a func it is a signature every
	// backend implements (e.g. "string.indexOf"): with no body every backend
	// must, and with one the body computes the same answer, so a backend
	// without the id may emit it instead -- the body's presence is the whole
	// of that distinction. On a component it is a widget one platform's
	// codegen emits, which the inliner leaves standing; on a struct a host type
	// one target spells and SNGL cannot describe (`go:chan`). Namespaced by
	// that target in both of the latter.
	Intrinsic string `json:",omitempty"`
	// Permissions are what an app the declaration is reached in asks its host
	// for, written by a target's own mark (`#[android.permission(…)]`) on the
	// native a target's override calls, and collected by that target's build
	// from every declaration the program reaches.
	Permissions []string `json:",omitempty"`
	// Services are the services an android app the declaration is reached
	// in declares in its manifest: what its #[android.service] marks name.
	Services []AndroidService `json:",omitempty"`
	// Manifest are the other manifest entries and files an android app the
	// declaration is reached in holds: what its #[android.feature],
	// #[android.queries], #[android.resource], #[android.asset] and
	// #[android.nativeLib] marks say.
	Manifest []ManifestElement `json:",omitempty"`
	// KtSources are the Kotlin files `#[kt.source(…)]` says the declaration
	// is implemented by, read when it was checked: a build that reaches the
	// declaration compiles them in, and one that does not ships none.
	KtSources []KtSource `json:",omitempty"`
	// GoExport is the name `#[go.export(…)]` gives a program's var, func or
	// type in the Go package the build generates.
	GoExport string `json:",omitempty"`
	// Foreign is what the declaration corresponds to outside SNGL. The tag is
	// load-bearing: without it Foreign.Name and Name collide in the encoder
	// and neither is written.
	Foreign `json:"Foreign,omitzero"`
}

// PkgPath is the path of the package that declared d, empty for a program's
// own declaration and for one nothing recorded a package for.
func (d *DeclInfo) PkgPath() string {
	if d.Pkg == nil {
		return ""
	}
	return d.Pkg.Path
}

// Foreign records what a declaration corresponds to outside SNGL: the package
// it lives in there, the name to emit for it, and whether SNGL can model it at
// all. A declaration with an empty Foreign is SNGL's own.
type Foreign struct {
	Path string // scheme-import package path (e.g. "fmt")
	// Name is the reference to emit, spelled the way the target language
	// spells it where it is used — qualified when the importer knows the
	// qualifier ("fmt.Sprintf", "api.Item"), bare otherwise.
	Name string
	// Scheme names the language the Name belongs to, for a correspondence a
	// #[foreign] mark declared. An importer answers the same question with
	// Origin's own type and leaves this empty.
	Scheme string
	// Origin identifies the foreign declaration this was read from, in a type
	// the importer defines. Two files that each resolve the same package get
	// their own *StructDef for one type, and comparing Origin is what makes
	// them the same type again. The importer's own struct type is the key:
	// two importers cannot collide however they spell a name, which a shared
	// string could not promise. Must be comparable — it is compared with ==.
	Origin any
	// Marked says a #[foreign] mark asserted this rather than an importer
	// reading it. The declaration is then still the program's own: a backend
	// emits it, so Name is a name to spell alongside that declaration and
	// never a reference redirecting to one the backend did not emit.
	Marked bool
	// Unusable is non-empty when SNGL cannot model the declaration precisely;
	// the checker rejects any reference to it. Only a foreign declaration can
	// be one: SNGL's own syntax cannot express a type SNGL has no name for.
	Unusable string
	// C is the C type a `#[c.native]` struct is, or a `#[c.native(…, cast)]`
	// function converts to, parsed from Name. Nil for a C function, whose
	// Name is the identifier to call.
	C *CType
	// Variadic says a C function takes a variable argument list, written
	// `#[c.native(…, variadic)]`: the declaration lists the arguments one
	// call of it passes.
	Variadic bool `json:",omitempty"`
	// CPointer says a C type no `*` is written in is a typedef of a pointer,
	// written `#[c.native(…, pointer)]`: an option of it is the pointer,
	// NULL for none.
	CPointer bool `json:",omitempty"`
	// Field says a C function's Name is a member of a C struct,
	// `Struct.member`, read through its first parameter, a pointer to the
	// struct, written `#[c.native(…, field)]`: called with more, the member
	// is a function pointer.
	Field bool `json:",omitempty"`
	// Also is the declaration's spelling in each other language that has
	// one: today a Go wrapper's (`#[go.native]`) beside a C declaration's,
	// which stays the primary, since every C pass reads it there. In finds
	// either.
	Also []Foreign `json:",omitempty"`
}

// In is the declaration's spelling in scheme, or nil where it has none.
func (f *Foreign) In(scheme string) *Foreign {
	if f.Name != "" && f.Scheme == scheme {
		return f
	}
	for i := range f.Also {
		if f.Also[i].Scheme == scheme {
			return &f.Also[i]
		}
	}
	return nil
}

// Func represents any function: top-level, type-attached method, or lambda.
//
// Foreign is set when the function originates from a scheme import (e.g.
// "go:fmt"); codegen reads it to emit the correct import and call.
// HasContextArg / HasErrorReturn describe shape adapter wrapping applied by
// the importer (leading context.Context stripped; trailing error unwrapped).
type Func struct {
	AST *ast.FuncDef // nil for lambdas and event handlers
	DeclInfo
	// Receiver is the type a method is declared on: its Decl is the
	// declaration whose member table holds it -- a struct, enum, unit or
	// component, or a namespace for a receiver naming a package (i18n). Nil
	// for a plain function. Held as the declaration rather than its name, so
	// a pass renaming the declaration renames the receiver with it.
	Receiver *Type
	// RecvParam is the implicit `this` of a method on a generic built-in whose
	// body is an expression -- `func list[T].push(item T) => …ListPush(this,
	// item)`. The checker binds it into the body's scope without putting it in
	// Params, because no call site passes one: the receiver arrives as
	// Call.Receiver. Anything substituting arguments for parameters has to bind
	// this one too, and needs a handle on it to do so.
	RecvParam      *Param `json:"-"`
	TypeParams     []TypeParam
	RecvTypeParams []TypeParam // receiver-level: ["T"] for func list[T].length()
	Params         []*Param
	Return         *Type
	// ReturnCAlias is the `#[c.native]` alias the return type was written as
	// (Param.CAlias's rule): what a C function hands back crosses as the C
	// type the alias spells, or, for sngl:language/c's `held` written as an
	// option's element, as the value a held parameter handed C.
	ReturnCAlias *Alias `json:",omitempty"`
	// CFrees is the C function freeing the string a C function answers,
	// sngl:language/c's #[frees]: the call copies the string and hands C's pointer
	// to it, NULL to none. Empty where the string is C's own.
	CFrees string `json:",omitempty"`
	Block  []Stmt // type-checked statements (expression bodies become a single Return)
	// PlatformOverrides holds the body each target implements this function
	// with, keyed by platform. The checker collects every registered target's;
	// ir.SpecializeForTarget swaps the chosen one into Block. Empty for a
	// function nobody overrides. A function has no state of its own, so the
	// Body's Vars are always empty -- it shares the type so one collapse rule
	// covers a component and a function alike.
	PlatformOverrides map[string]Override `json:",omitempty"`
	// LanguageOverrides is the same, keyed by language. A declaration may be
	// overridden on either axis; the platform's wins where both apply.
	LanguageOverrides map[string]Override `json:",omitempty"`
	// SpecializedFor is the target whose override body was swapped into Block,
	// so a second swap for the same target is a no-op rather than a reset of
	// the block lowering has since rewritten.
	SpecializedFor string `json:",omitempty"`
	// Purity is what the purity fixpoint inferred from the body, and drives
	// the optimizer. Const is what the declaration says: `const func`, a
	// contract the checker holds the body to and callers may rely on. Only
	// Const makes a call a compile-time value (IsConst).
	Purity    Purity
	Const     bool `json:",omitempty"`
	Untracked bool `json:",omitempty"`
	// WritesUntracked is what Purity leaves out: such a function is Readonly, yet
	// calling it twice differs from calling it once.
	WritesUntracked bool `json:",omitempty"`
	IsTest          bool
	// KtOverride is the host method `#[kt.override(…)]` says runs this func,
	// written in a component's body: android's Activity overrides the method
	// and calls it. Empty for every other function.
	KtOverride string `json:",omitempty"`
	// KtOverrideSuper is when the overridden method calls the inherited one,
	// the mark's `super`: "after" the funcs naming it, or "never". Empty for
	// before, the default.
	KtOverrideSuper string `json:",omitempty"`
	// KtOverrideClass is the host class a #[kt.override] func is a method of:
	// its own component's where that is a class, else the activity whose
	// content its component's instance was spliced into; "" under none. Set
	// where the splice clones the func (lower's expandCall): at codegen every
	// func is an `__instN` and the component it came from is gone.
	KtOverrideClass string `json:",omitempty"`
	// Frees is set on a record's destroy (internal/lower/placerecords.go):
	// as it returns, the function gives back its first parameter, a box,
	// and what each of the box's fields kept. A language that collects its
	// memory has nothing to do for it.
	Frees bool `json:",omitempty"`
	// Trigger is the event of its component a target's override says how a
	// test raises, for a method written as that override
	// (`func ui.select[T].change[platform](value)`); empty for every other
	// function. A test's trigger of the event calls it.
	Trigger        string `json:",omitempty"`
	Reads          []*Var // vars the body reads itself; what it calls reads is the callee's
	Writes         []*Var // vars the body mutates itself, likewise
	HasContextArg  bool
	HasErrorReturn bool
	CanError       bool // set by effect analysis; true if body raises or calls a CanError func
	IsAsync        bool // for native imports: declared async (e.g. TS Promise<T>). For SNGL funcs: set by effect analysis when body transitively calls an IsAsync func.
	// OffLoop is a function a goroutine runs whole, which hands the drawing
	// thread what it does with the program's state.
	OffLoop bool `json:",omitempty"`
	// NativeMethod is the `method` flag on a native mark: the identifier is
	// invoked *on* its first argument rather than passed it. A host API is one
	// shape or the other and the name cannot say which -- cairo takes the
	// context first, a CanvasRenderingContext2D method is called on it.
	NativeMethod bool `json:",omitempty"`
	// NativeNamedArgs is the `named` flag: the call passes its arguments by
	// name, using this declaration's own parameter names. A host function with
	// defaults in the middle of its parameter list needs it -- reaching a
	// later one positionally means supplying every default before it.
	NativeNamedArgs bool `json:",omitempty"`
	// NativeSchedules is the `schedules` flag: the host identifier invokes a
	// callback it is handed from the loop it owns, rather than inline on the
	// caller's thread. On a target that draws on one thread that loop *is* the
	// drawing thread, so such a callback is a body passAsyncOffload has to be
	// able to enter -- see nativeCallbackFuncs.
	//
	// Stated rather than inferred, for the reason a foreign declaration's body
	// is never read: nothing about a call's shape says when the callee runs it.
	NativeSchedules bool `json:",omitempty"`
	Synthesized     bool `json:"-"` // true if generated by a lower pass (e.g. passReactivity __renderSlotN)
	// MutatesReceiver says a call writes through its first argument in place,
	// so reactivity treats a statement-level call as a write to the receiver's
	// variable and a backend emits an in-place mutation.
	MutatesReceiver bool
	// BuildOnly says only the build's evaluator answers this intrinsic: no
	// target emits a call to it, so a call left unfolded is a build error.
	BuildOnly bool

	// Lowered is what the lowering passes recorded about this function for
	// codegen. Zero until lowering runs; nothing before it may read it.
	Lowered FuncLowering `json:"-"`
	// Releases is the type this function gives back where it is the release
	// Package.ReleaseFor synthesized for a type owned by what it holds; a
	// declared release is named by its struct instead (StructDef.Release).
	Releases *Type `json:"-"`
	// Protocol is the operation a #[gen.protocol] mark names, ProtocolNone
	// otherwise. The component it serves holds it (Component.Protocol).
	Protocol ProtocolOp `json:",omitempty"`
	// GenEntry marks a function of a target's package the generated entry
	// calls, sngl:x/gen's #[entry]: lower.LibFuncs promotes it into each
	// build whose entry calls it (Package.Entries).
	GenEntry bool `json:",omitempty"`
}

// ProtocolOp is one operation of the protocol a platform builds an
// #[intrinsic] component's widget with (sngl:x/gen's Protocol).
type ProtocolOp string

const (
	ProtocolNone    ProtocolOp = ""
	ProtocolCreate  ProtocolOp = "create"
	ProtocolAppend  ProtocolOp = "append"
	ProtocolRemove  ProtocolOp = "remove"
	ProtocolConnect ProtocolOp = "connect"
	ProtocolSet     ProtocolOp = "set"
	ProtocolOn      ProtocolOp = "on"
	// ProtocolInsertBefore is a component's, beside its append.
	ProtocolInsertBefore ProtocolOp = "insertBefore"
	// ProtocolHandle, ProtocolAttach and ProtocolDetach are a build-target
	// node's, as connect is, for a platform asking for placement.
	ProtocolHandle ProtocolOp = "handle"
	ProtocolAttach ProtocolOp = "attach"
	ProtocolDetach ProtocolOp = "detach"
	// ProtocolContents is a build-target node's too: the container a
	// component built as a record renders into, where its body renders more
	// than one node or a slot at its top.
	ProtocolContents ProtocolOp = "contents"
	// ProtocolAnchor is a build-target node's too: the hidden node a render
	// slot keeps in its container, which its entries go before.
	ProtocolAnchor ProtocolOp = "anchor"
	// ProtocolRedraw is a component's: how a canvas is asked to paint its
	// drawing again.
	ProtocolRedraw ProtocolOp = "redraw"
	// ProtocolFire is a component's, by the event: how a test fires the
	// event as the host would (#[gen.fires]).
	ProtocolFire ProtocolOp = "fire"
)

// NodeProtocol is the functions a platform declares to build an #[intrinsic]
// component's widget with, which lowering splices into the node operations
// it makes so that every call to the host is IR a pass can see.
type NodeProtocol struct {
	Create *Func
	Append *Func
	Remove *Func
	// InsertBefore puts a child ahead of another of the component's.
	InsertBefore *Func
	// Connect is held by a build-target node, not by the component: one
	// connects a handler to every widget its platform makes.
	Connect *Func
	// Handle, Attach and Detach are a build-target node's too: the type every
	// node is held as, and how a node at the program's root is shown and
	// taken away (passPlacement).
	Handle *Func
	Attach *Func
	Detach *Func
	// Contents makes the container a component's body renders into where
	// it renders more than one node, or a slot, at its top.
	Contents *Func
	// Anchor is the node a render slot's entries go before, where the slot
	// renders into a container it shares with nodes written around it.
	Anchor *Func
	// Redraw asks a canvas to paint its drawing again.
	Redraw *Func
	// Set is each prop's set, by the prop's name.
	Set map[string]*Func
	// On is each event's own connect, by the event's name, which a node of
	// the component is connected through in place of the platform's.
	On map[string]*Func
	// Fire is how a test fires each event, by the event's name: the node and
	// what the test hands the event, put where the host reads it, and the
	// host's report raised (passPlacement).
	Fire map[string]*Func
}

// Funcs is every function declared for an operation, in a stable order: the
// operations', then each prop's set, event's connect and event's fire by
// name.
func (p *NodeProtocol) Funcs() []*Func {
	if p == nil {
		return nil
	}
	var out []*Func
	for _, fn := range []*Func{p.Create, p.Append, p.Remove, p.InsertBefore, p.Contents, p.Anchor, p.Redraw, p.Connect, p.Handle, p.Attach, p.Detach} {
		if fn != nil {
			out = append(out, fn)
		}
	}
	for _, m := range []map[string]*Func{p.Set, p.On, p.Fire} {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			out = append(out, m[k])
		}
	}
	return out
}

// Handler is the function declared to connect event, nil where none is.
func (p *NodeProtocol) Handler(event string) *Func {
	if p == nil {
		return nil
	}
	return p.On[event]
}

// Firer is the function declared to fire event, nil where none is.
func (p *NodeProtocol) Firer(event string) *Func {
	if p == nil {
		return nil
	}
	return p.Fire[event]
}

// Setter is the function declared to set prop, nil where none is.
func (p *NodeProtocol) Setter(prop string) *Func {
	if p == nil {
		return nil
	}
	return p.Set[prop]
}

// Op is the function declared for op, nil where none is.
func (p *NodeProtocol) Op(op ProtocolOp) *Func {
	if p == nil {
		return nil
	}
	switch op {
	case ProtocolCreate:
		return p.Create
	case ProtocolAppend:
		return p.Append
	case ProtocolRemove:
		return p.Remove
	case ProtocolConnect:
		return p.Connect
	case ProtocolInsertBefore:
		return p.InsertBefore
	case ProtocolHandle:
		return p.Handle
	case ProtocolAttach:
		return p.Attach
	case ProtocolDetach:
		return p.Detach
	case ProtocolContents:
		return p.Contents
	case ProtocolAnchor:
		return p.Anchor
	case ProtocolRedraw:
		return p.Redraw
	}
	return nil
}

// FuncLowering is what the lowering passes record on a function for codegen
// to read: scratch space of the pipeline's back half, kept apart from what
// the declaration and the checker say so that nothing earlier mistakes it for
// either. A value rather than a pointer, so a Func copied to give it a
// receiver carries its own.
type FuncLowering struct {
	// CopyOf is the trigger a splice copied this one from, onto the owner it
	// landed in: a test's call of the trigger follows the copies down to the
	// one the build keeps, through splices that recorded none.
	CopyOf *Func
	// Library says the func is a library component's method, copied onto the
	// owner its instance was spliced into.
	Library bool
	// InstanceOf is the generic func this one is a copy of at bound types.
	InstanceOf *Func
	// SlotRender says this is a reactive slot's __renderSlot<N>: a body of
	// node operations that renders into the `parent` its one parameter names.
	// Synthesized does not answer that -- an effect's settle halves and the
	// focus-order navigation funcs are synthesized too, and take no parameter
	// at all -- and the platforms that give a slot render a host-typed
	// container parameter were giving those one as well.
	SlotRender bool
	// SlotPos is where a slot render's `if` or `for` is written, and SlotLoop
	// says it is a `for`: what a diagnostic names instead of __renderSlot<N>.
	SlotPos  ast.Pos
	SlotLoop bool
	// Paints says this is the handler a canvas painted through its
	// protocol is handed its drawing as (lower's passCanvasPaint): what it
	// reads is what the canvas redraws for.
	Paints bool
	// AsyncHoist says this is a computed passAsyncReactive synthesized for an
	// async subexpression a view prop read: a zero-argument body returning it,
	// lowered as a named async computed is. Said here rather than read off the
	// `__hoist_` its name is spelled with.
	AsyncHoist bool
	// Tag and Event record the originating
	// component tag and event name when passDeclarative promotes an
	// inline node-attached handler into a top-level Func. Platforms
	// consume these to rewrite the handler signature/body to match
	// the host widget's callback shape (e.g. fyne's Entry.OnChanged
	// takes a single string param rather than the SNGL InputEvent).
	Tag   string
	Event string
	// ComponentEvents are the events a *program* wrote, when this
	// handler serves any. A platform override subscribes to its host widget's
	// event and re-raises the component's -- gtk4's button is
	// `@clicked { click() }` -- so by the time a handler is promoted its name
	// is the host's ("clicked") and the name a test can write ("click") is
	// gone. Recorded where the two are still both visible: the substitution
	// that replaces the `click()` emit with the program's own block. One host
	// event may raise several, in order: gtk4's entry's activate is the
	// field's change and then its submit.
	ComponentEvents []string
	// WriteBack says passPropBindings synthesized this handler to write a
	// two-way prop's report back to the var its `prop` bound: no event a
	// program wrote, so not one a test names.
	WriteBack bool
	// Node is the synthesized node id (`__nN`) the handler was
	// attached to. A tag identifies the *kind* of node and no more, so a
	// platform whose components all lower to a handful of primitives has to
	// ask about the instance to learn anything about it.
	Node string
	// LocalRefs is populated by lower's passNodeEscape (MutationModel
	// platforms only): the set of synthesized widget ref ids (__nN)
	// created in this function's Block that do NOT escape to any other
	// scope. Codegen translators emit these as function-local variables
	// rather than shared Model fields. nil when the pass did not run.
	// See internal/lower/node_escape.go and Component.LocalRefs.
	LocalRefs map[string]bool
	// HostReceiver is the host type a generator made this function a method
	// of when it rebuilt it -- fyne's and gtk4's `Model`, which no SNGL type
	// is. Receiver stays what the declaration said.
	HostReceiver string
}

func (f *Func) SymName() string { return f.Name }
func (f *Func) SymType() *Type  { return &Type{Kind: TypeFunc, Sig: f.FuncSig()} }

// IsExported reports whether the function is part of its package's public
// API. Both the receiver (if any) and the method name must be exported.
// IsMethod reports whether f is called on a receiver: one the declaration
// names, or the host type a generator made it a method of.
func (f *Func) IsMethod() bool { return f.Receiver != nil || f.Lowered.HostReceiver != "" }

// RecvName is the name f's receiver is spelled by: the host type a generator
// made it a method of where one did, and otherwise the declaration it was
// declared on. Empty for a plain function.
func (f *Func) RecvName() string {
	if f.Lowered.HostReceiver != "" {
		return f.Lowered.HostReceiver
	}
	return receiverName(f.Receiver)
}

// RecvDecl is the declaration f is a method of, as v holds it, nil for a
// plain function.
func (f *Func) RecvDecl(v View) Symbol {
	if f.Receiver == nil {
		return nil
	}
	return f.Receiver.Decl.In(v)
}

// OnComponent reports whether f is a method of a component, whose receiver is
// the instance's state, rather than of a type, whose receiver is a value the
// caller passes.
func (f *Func) OnComponent() bool {
	_, ok := f.RecvDecl(nil).(*Component)
	return ok
}

// OnType reports whether f is a method of a type: a struct, an enum, a unit
// or a built-in such as list, called on a value it is handed first.
func (f *Func) OnType() bool { return f.IsMethod() && !f.OnComponent() }

// IsStatic reports whether f is a method of a declared type that is called on
// the type rather than a value, `Money.zero()`: it has no receiver, and its
// first parameter, if any, is not the type, nor a copy of the generic one it
// was declared on.
func (f *Func) IsStatic() bool {
	recv := f.RecvDecl(nil)
	if !f.OnType() || recv == nil || f.RecvParam != nil || f.Lowered.HostReceiver != "" {
		return false
	}
	if len(f.Params) == 0 {
		return true
	}
	p := f.Params[0]
	if p.Receiver || p.Type == nil {
		return false
	}
	t := p.Type
	if t.Kind == TypeRef && len(t.Elems) == 1 {
		t = t.Elems[0]
	}
	if t.Decl.Raw == nil {
		return true
	}
	if t.Decl.Raw == recv {
		return false
	}
	sd, ok := t.Decl.Raw.(*StructDef)
	return !ok || sd.InstanceOf == nil || Symbol(sd.InstanceOf) != recv
}

// receiverName names a receiver type by its declaration, or by its kind for a
// built-in constructor whose declaration was not to hand.
func receiverName(t *Type) string {
	if t == nil {
		return ""
	}
	if t.Decl.Raw != nil {
		return t.Decl.Raw.SymName()
	}
	switch t.Kind {
	case TypeList:
		return "list"
	case TypeMap:
		return "map"
	case TypeIter:
		return "iter"
	case TypeOption:
		return "option"
	case TypeRef:
		return "ref"
	case TypeString:
		return "string"
	case TypeBool:
		return "bool"
	case TypeInt:
		return "int"
	case TypeFloat:
		return "float"
	}
	return ""
}

// ReceiverNamed stands in for the receiver of a method whose name resolves to
// no type -- reported where the method is attached, or a probe asking only
// what the method is called: invalid, carrying the name, which is all a
// reader takes off one.
func ReceiverNamed(name string) *Type {
	return &Type{Kind: TypeInvalid, Decl: SymRef(&Namespace{Name: name})}
}

func (f *Func) IsExported() bool {
	if f.IsMethod() && !isExportedName(f.RecvName()) {
		return false
	}
	return isExportedName(f.Name)
}

// FuncSig builds the FuncSig for this function.
func (f *Func) FuncSig() *FuncSig {
	return &FuncSig{
		Params:         f.Params,
		Return:         f.Return,
		TypeParams:     f.TypeParams,
		RecvTypeParams: f.RecvTypeParams,
		Purity:         f.Purity,
	}
}

// Var represents a constant or variable declaration.
//
// Foreign is set when the var originates from a scheme import.
type Var struct {
	AST ast.Stmt // original ConstDecl or VarDecl
	DeclInfo
	Type    *Type
	Init    Expr // checked initializer (nil if none)
	IsConst bool
	// Option says the command line may give this const its value
	// (`#[build.opt]`, `--opt name=value`); Init is then the default.
	Option      bool `json:",omitempty"`
	Synthesized bool `json:"-"` // true if generated by a lower pass (e.g. passReactivity __slotN)

	// NodeHandle marks the binding a `#id` on a visual node declares: a handle
	// to the rendered instance, which every target stores wherever it keeps the
	// tree rather than as a local. The marker is the declaration's, because
	// IsElementRef is a fact about a *reference* (ir.Ident) and a read of a
	// program-written `#id` does not carry it -- only the `__nN` handles a
	// lowering pass synthesizes do. Reading the reference is what left a
	// `#[c.native]` method call emitting `C.gtk_progress_bar_pulse(bar)` against
	// a field the same file declares as `m.bar`.
	//
	// It answers *where the handle lives* and nothing about what may be read
	// off it. A prop read still does not compile on fyne or gtk4 -- there is no
	// getter counterpart to the platform hook the write side uses -- so the
	// only read that works on those is a native call's receiver.
	NodeHandle bool `json:"NodeHandle,omitempty"`
	// Written is the id a program wrote for a node handle a lowering renamed,
	// which a diagnostic names; empty where it keeps the name it was written
	// with.
	Written string `json:"-"`

	// Cell marks the state lowering gives a two-way prop the call site left
	// unbound (UnboundProps): a var of the component passImplicitState wraps
	// the node in. A read of the prop off the node's `#id` names it, from
	// outside that component, so the inliner repoints the read at the one
	// copy it splices. Copied with the var, so a clone says it too.
	Cell bool `json:"-"`

	// Provided marks the var passContext gives a component for a context it
	// reads: its call site sets it, as it sets a prop, so it is no state of
	// the instance.
	Provided bool `json:"-"`

	// Library says the var is a library component's, copied onto the owner its
	// instance was spliced into.
	Library bool `json:"-"`

	Untracked bool `json:",omitempty"`

	// SelfOf is the host class whose `this` the var is: a #[kt.self] var.
	// Copied with the var, so the build's copy and each splice's (`__instN`)
	// say it too, which is how a backend finds the class once the component
	// declaring it is inlined.
	SelfOf *HostClass `json:"-"`
}

func (v *Var) SymName() string { return v.Name }

// WrittenName is the name the program wrote for v.
func (v *Var) WrittenName() string {
	if v.Written != "" {
		return v.Written
	}
	return v.Name
}
func (v *Var) SymType() *Type { return v.Type }

// IsExported reports whether the var/const is part of its package's
// public API.
func (v *Var) IsExported() bool { return isExportedName(v.Name) }

// Body is what a declaration renders: its statements and the state they read.
// The two travel together -- a var belongs to the body that declares it, and a
// body swapped in without its vars reads names nothing declared -- so an
// override carries one of these rather than an entry in each of two maps that
// have to be kept in step.
type Body struct {
	Vars  []*Var
	Stmts []Stmt
	// The three below travel for the same reason Vars does. BodyDecls is what
	// links a component nested in this body to its owner (ir.BodyOwners).
	BodyDecls []Symbol `json:"-"`
	Funcs     []*Func
	// Methods is the receiver's member table, per body rather than merged, so
	// two targets may each write a `func helper`.
	Methods map[string]*Func `json:"-"`
}

// Override is the body one target implements a declaration with, and what the
// override says beyond its body.
type Override struct {
	Body
	// Const is the override's own `const` prefix. The component a target
	// renders is const when its base declaration is or this is.
	Const bool `json:",omitempty"`
	// Pkg is the package a program's override is written in, which is who
	// a handler in it runs as at build time -- a family's gen.emit
	// @generate. Nil for a target package's override, which is library
	// source and trusted.
	Pkg *Package `json:"-"`
	// RecvParam is the `this` a function override's body names where the
	// declaration it overrides bound none, installed with the body.
	RecvParam *Param `json:"-"`
}

// HostClass is the host class a component is: #[android.component] says
// which kind, and its #[kt.self] var is the class's `this`.
type HostClass struct {
	// Name is the class's name: the #[kt.self] argument, or the component's
	// name with its first letter raised.
	Name string
	// Base is the class extended: the self var's type, a #[kt.native] struct.
	Base *Type
	// SelfVar is the component's #[kt.self] var, as checked: a build finds
	// its own copy by the copy's SelfOf.
	SelfVar *Var
	// Component is the declaring component's name, which a read of the self
	// var while no instance is alive names.
	Component string
	// Kind is "activity", "service", "receiver" or "application".
	Kind string
	// NameProp is the const prop a render names its class in
	// (#[android.component(name=…)]), "" where every render is of Name's.
	NameProp string
	// Library is true where the component is declared in a library package.
	Library bool
	// Provides are the contexts the component provides with its self var,
	// `host(self) { … }`: a method of the class reads each as its `this`.
	// The checked declarations, shared by every clone and build, as
	// Param.Context is: a reader compares through Of.
	Provides []*Context `json:"-"`
	// Own is the component's own #[kt.override] funcs as written, which a
	// method of the class calls ahead of other components' funcs naming it.
	// A build's copy of a func keeps its AST, so it is found by that.
	Own []*ast.FuncDef `json:"-"`
}

// Component represents a resolved component declaration.
type Component struct {
	// LibraryProps are the props each instance names a Maven library in:
	// #[android.libraryFrom], with the one that says a library needs the JVM
	// tools where the mark names it. Nil for every other component.
	LibraryProps *LibraryProps `json:",omitempty"`
	// Launches says the component makes the activity around it the launcher's
	// (#[android.launches]).
	Launches bool `json:",omitempty"`
	// ManifestTag is the XML element #[manifest.element] names, each
	// instance being one such element of an android app's manifest; ""
	// otherwise.
	ManifestTag string `json:",omitempty"`
	// HostClass is the host class the component is: #[android.component]
	// with its #[kt.self] var. Nil for every other component.
	HostClass *HostClass `json:",omitempty"`
	AST       *ast.ComponentDecl
	DeclInfo
	// Family is the family this component is a member of, named in its return
	// position: a component that is itself a member of `build.family`. Nil for
	// a component that belongs to no family: it may be placed in any of them
	// and may contain none of their members.
	Family Ref[*Component] `json:"-"`
	// FamilyTypeArgs are the type arguments the return position hands a generic
	// family, in terms of the member's own type parameters: `page[T, M]`
	// returning `_page[M]` holds M here. Nil for a family that takes none.
	FamilyTypeArgs []*Type `json:"-"`
	// Eventless is the #[family.eventless] mark on a family: its members raise
	// no events, an #[intrinsic] primitive's being the target calling in.
	Eventless bool `json:",omitempty"`
	// Data says the component names itself as its family: it is a record of
	// its props, never rendered, and a slot of its type is a list of them its
	// container reads (SlotDecl.Values). Family is then the component itself.
	Data bool `json:",omitempty"`
	// Record is the struct a data component's values are: a field per prop.
	// Nil for any other component.
	Record Ref[*StructDef] `json:"-"`
	// FamilyParam is the return position when it names one of the component's
	// own type parameters, for a wrapper whose family is whatever it was
	// handed: the TypeTypeParam it resolved to, as Tree is the family it
	// resolved to otherwise. Nil Tree and a FamilyParam is a third state:
	// tree-less at the declaration, and a member of whatever its children
	// turn out to be at each call site.
	FamilyParam *Type `json:",omitempty"`
	// Bodyless is a declaration written with no block at all, as against one
	// written `{}`, which renders nothing. The two are different declarations
	// and only this says which: ast.StmtBlock.IsDefined() reports whether a
	// block came from source, so a component Convert rebuilt has none either
	// way, and reading it as "has a body" printed every empty-bodied component
	// back as a signature.
	Bodyless bool `json:",omitempty"`
	// Const is the `const` prefix: the render depends only on the props. An
	// override's is its base's or its own.
	Const bool `json:",omitempty"`
	// Wildcard is the RE2 pattern from #[platforms.wildcard]: a name nobody
	// declared in this component's package namespace resolves to this
	// component when the pattern matches the whole name. Empty for an
	// ordinary component, which only its own name reaches.
	Wildcard string `json:",omitempty"`
	// KeyedCopy marks a component built at run time a test reaches one copy
	// of an instance of, which is handed the copy's key (ir.CopyProp) and
	// listed under it where its root is bound.
	KeyedCopy bool `json:",omitempty"`
	// SpecializedFor is the target whose override body was swapped into Body
	// and Vars, so a second swap for the same target is a no-op instead of a
	// reset of everything lowering has since added.
	SpecializedFor string `json:",omitempty"`
	// DeclaredBody is the body the declaration itself writes, kept the first
	// time an override is swapped into Body: a node a target renders with the
	// declaration's own body rather than its override -- a nav.link in a
	// surface that navigates in place, on a target whose links are addresses
	// -- reads it here. Nil until a swap, when Body still is it.
	DeclaredBody []Stmt `json:"-"`
	// WildcardInto names the prop the matched name binds to, from the mark's
	// second argument. Without it the name a wildcard matched reaches nothing:
	// the component was resolved by a name it has no way to read.
	WildcardInto string `json:",omitempty"`
	// Gen is what the sngl:x/gen marks said about what this declaration
	// generates: a target's build node carries the capabilities of the target,
	// and a platform primitive carries what its own rendered nodes support.
	// Nil for the components that are neither, which is nearly all of them.
	Gen *GenCaps `json:",omitempty"`
	// TypeParams are the component's generic parameters, in declaration
	// order -- ["T"] for `component effect[T any](on T)`. Bound at the call site
	// from the props supplied there, the same way a func's are bound from its
	// arguments.
	TypeParams []TypeParam `json:",omitempty"`
	Props      []*Prop
	Slots      []*SlotDecl `json:",omitempty"`

	ChildrenType *Type
	// Body is what the component renders: its statements and the vars,
	// funcs, member table and body-scoped declarations they read. A target's
	// override is swapped in whole (SpecializeForTarget).
	Body
	// PlatformOverrides holds the body each target implements this component
	// with, keyed by platform, and LanguageOverrides the same keyed by
	// language --
	// a declaration may be overridden on either axis, and the platform's wins
	// where both apply.
	//
	// The checker fills these for every registered target, because it does not
	// know which one a build picks; ir.SpecializeForTarget swaps the chosen
	// one into the declaration before the passes that read a body run. nil for
	// a component nobody overrides.
	PlatformOverrides map[string]Override `json:"-"`
	LanguageOverrides map[string]Override `json:"-"`
	// Protocol is what the #[gen.protocol] functions declared beside this
	// #[intrinsic] component build its widget with; nil for one whose
	// platform's generator answers every operation itself.
	Protocol *NodeProtocol `json:"-"`
	// LocalRefs is populated by lower's passNodeEscape (MutationModel
	// platforms only): the set of synthesized widget ref ids (__nN)
	// created in this component's Body that do NOT escape to any other
	// scope (updater/handler/slot func). Codegen translators emit these
	// as function-local variables rather than shared Model fields, so a
	// recursive component's render method gets fresh locals per frame.
	// nil when the pass did not run. See internal/lower/node_escape.go.
	LocalRefs map[string]bool `json:"-"`
}

// RestSlot is the slot the children a caller writes bare go to, or nil for a
// component that accepts none.
func (c *Component) RestSlot() *SlotDecl {
	if c == nil {
		return nil
	}
	for _, s := range c.Slots {
		if s.Rest {
			return s
		}
	}
	return nil
}

func (c *Component) SymName() string { return c.Name }
func (c *Component) SymType() *Type  { return &Type{Kind: TypeComponent, Decl: SymRef(c)} }

// IsExported reports whether the component is part of its package's
// public API.
func (c *Component) IsExported() bool { return isExportedName(c.Name) }

// Prop is a resolved component property.
type Prop struct {
	// Frozen says the checked package holds it, shared by every build
	// (FreezeShared). A build's copy is not.
	Frozen bool `json:"-"`
	// Construct is the #[macro.construct] mark: the prop is read while the
	// instance is being built and never again, so writing it afterwards would
	// reach nothing. Lowering gives such a prop no setter and rebuilds the
	// instance when its value changes. False for an ordinary prop, which the
	// instance absorbs in place.
	Construct bool `json:",omitempty"`
	// Const is the `const` prefix: the argument at every call site is a
	// compile-time value, and so is the default. Sym.Const mirrors it.
	Const bool `json:",omitempty"`
	// Report says passPropBindings declared the event, to report each write of
	// the two-way prop it is named for.
	Report bool `json:",omitempty"`
	// DefaultWritten records that the declaration gave this prop a default,
	// from registration on. Default itself is checked with the declaring
	// component's body, so a call checked first sees nil there; what makes
	// the prop optional is that one was written.
	DefaultWritten bool `json:",omitempty"`
	Name           string
	// Type is the declared type: `ref[T]` for a two-way prop, until
	// passPropBindings leaves it the T it holds and an event reporting its
	// writes (Report).
	Type    *Type
	Default Expr // nil if no default
	// Wildcard is the RE2 pattern from #[platforms.wildcard] written on the
	// prop: a prop name nobody declared is accepted at a call site when the
	// pattern matches it whole, and its value checked against Type. Empty for
	// an ordinary prop, which only its own name binds.
	Wildcard string `json:",omitempty"`
	// Connects is the name the host knows the event by, from #[gen.connects];
	// empty where it is the event's own.
	Connects string `json:",omitempty"`
	// Doc is the comment written on the prop in its declaration
	// (ast.CommentDoc).
	Doc string `json:",omitempty"`
	// Sym is the Param that Idents referring to this prop inside the
	// component body resolve to. A prop is declared into the body's scope as
	// a parameter; the checker visits a component's bodies more than once, so
	// the symbol is minted once here rather than per pass.
	Sym *Param `json:"-"`
}

// TwoWay reports whether p is a two-way prop, declared `ref[T]`: a cell the
// call site may bind and the component writes.
func (p *Prop) TwoWay() bool { return p != nil && p.Type != nil && p.Type.Kind == TypeRef }

// Holds is the type of the value p holds: T for a `ref[T]`.
func (p *Prop) Holds() *Type {
	if p.TwoWay() && len(p.Type.Elems) == 1 {
		return p.Type.Elems[0]
	}
	return p.Type
}

// NewEvent is an event of that name whose handler receives params.
func NewEvent(name string, params []*Param) *Prop {
	e := EventOf(name, FuncOf(params, nil))
	e.Sym = &Param{Name: name, Type: e.Type, Event: true}
	return e
}

// EventOf is an event of that name and func type, its Sym yet to be minted as
// a declared prop's is.
func EventOf(name string, typ *Type) *Prop {
	return &Prop{Name: name, Type: typ, Default: &Literal{Type: TypNull, Value: "null"}, DefaultWritten: true}
}

// IsEvent reports whether p is an event: a func with no result that defaults
// to null, so a caller may leave it out and calling it then does nothing.
func (p *Prop) IsEvent() bool {
	if p == nil || p.Const || p.Type == nil || p.Type.Kind != TypeFunc || p.Type.Sig == nil {
		return false
	}
	if r := p.Type.Sig.Return; r != nil && r.Kind != TypeVoid {
		return false
	}
	lit, ok := p.Default.(*Literal)
	return ok && lit.Type != nil && lit.Type.Kind == TypeNull
}

// Params are what a handler of the event p receives, in order. A handler
// binds them by position and may stop short, so the names are documentation
// rather than contract, and one a pass made carries none.
func (p *Prop) Params() []*Param {
	if p == nil || p.Type == nil || p.Type.Sig == nil {
		return nil
	}
	return p.Type.Sig.Params
}

// Reports is the event passPropBindings declared to report the writes of c's
// two-way prop name, or nil.
func (c *Component) Reports(name string) *Prop {
	if e := c.EventNamed(name); e != nil && e.Report {
		return e
	}
	return nil
}

// SlotDecl is a resolved slot declaration: a parameter whose type is a
// component type.
type SlotDecl struct {
	// Frozen says the declaration is a checked package's, shared by every
	// build (Freeze). A build reads its own through Of.
	Frozen bool `json:"-"`
	Name   string
	// Doc is the comment written on the slot in its declaration.
	Doc string `json:",omitempty"`
	// Params are what the slot is invoked with. They carry names as well as
	// types, the way FuncSig.Params does, because a slot's structural match is
	// by name -- so a name written in the type is part of the contract and
	// renaming one is a breaking change, not an edit to a comment. An entry
	// with no name written carries "".
	Params []*Param `json:",omitempty"`
	// Content is what each supplied node must be; Card is how many are
	// accepted. Absent, a slot takes any number of components.
	Content *Type    `json:",omitempty"`
	Card    SlotCard `json:",omitempty"`
	// Rest says the slot was declared `...component`: it collects the children
	// a caller writes bare, rather than being populated by name. At most one
	// per component, and a component without one accepts no children at all.
	Rest bool `json:",omitempty"`
	// Slots are the invocation list's component-typed entries: content an
	// insertion populates by name and a population binds by position. Index
	// is where an entry sits in its slot's invocation list, which Params and
	// Slots each hold only their half of.
	Slots []*SlotDecl `json:",omitempty"`
	Index int         `json:",omitempty"`
	// Const is the `const` prefix on the slot parameter: a population is held
	// to a const component's render rule.
	Const bool `json:",omitempty"`
	// Values is the prop a slot of a data family is read through: a list of
	// the family's records, which lower.DataFamilies builds from the
	// population at each call site. The slot itself is never inserted.
	Values *Prop `json:"-"`
	// Shows is set on the slot a container is given for the content of a data
	// family's records: the family's content slot (Component.ContentSlot),
	// whose population each record was written with. `t.content` in the
	// container's body inserts it, handed the record, and lower.DataFamilies
	// populates it at each call site with the content of every record, chosen
	// by the record's RecordID. Nil on every other slot.
	Shows *SlotDecl `json:"-"`
	// Inserts is how many times the body inserts a named slot, and so how many
	// copies of its population render: what a ref read through it is wrapped
	// in. A rest slot is inserted exactly once and counts nodes with Card.
	Inserts SlotInserts `json:",omitempty"`
}

// SlotInserts is how many times a named slot is inserted: its declared type's
// `option[…]` or `list[…]` wrapper, or neither.
type SlotInserts string

const (
	InsertOne      SlotInserts = ""       // exactly once, where it always renders
	InsertOptional SlotInserts = "option" // at most once, possibly conditionally
	InsertMany     SlotInserts = "list"   // any number of times
)

// InsertsOf is how often c renders what fills slot. That is the slot's
// declared count, except where c says more: a nav page's content is mounted
// only while its stack shows the page, and a data record's while its container
// shows the record -- once for each thing it hands content that binds what it
// is handed, a table column's cell once a row.
func (c *Component) InsertsOf(slot *SlotDecl) SlotInserts {
	if c.Data && slot.Rest && len(slot.Params) > 0 {
		return InsertMany
	}
	if (c.Builtin == BuiltinNavPage || c.Data) && slot.Rest {
		return InsertOptional
	}
	return slot.Inserts
}

const EntryPrefix = "__entry"

// RecordID is the field a data family's record carries when the family
// declares content: which of the records written at the call site it is, so
// the container's content slot can show what that one was written with.
const RecordID = "__id"

// ContentSlotName is the hidden slot a container taking fam's records is given
// for their content (SlotDecl.Shows).
func ContentSlotName(fam *Component) string { return "__" + fam.Name + "_content" }

// Arity is how many names a population of the slot binds.
func (s *SlotDecl) Arity() int { return len(s.Params) + len(s.Slots) }

// EntryAt is the component entry at position i of the invocation list, or nil
// when i is a value; value is then that value's index into Params.
func (s *SlotDecl) EntryAt(i int) (entry *SlotDecl, value int) {
	value = i
	for _, e := range s.Slots {
		if e.Index == i {
			return e, -1
		}
		if e.Index < i {
			value--
		}
	}
	return nil, value
}

// SlotCard is how many nodes a slot accepts.
type SlotCard string

const (
	SlotAny      SlotCard = ""         // any number; the default
	SlotOne      SlotCard = "one"      // exactly one, from family.one[T]
	SlotOptional SlotCard = "optional" // none or one, from option[T]
)

// Timer represents a timer declaration at the component or package level.
// The timer body is a Func so codegen can reuse function transform logic.
// Output is one language/platform pair a root of the program builds -- an
// artifact, or a `ui.app` on one platform -- with the options it carries.
// Only permitted in the program's own package.
//
// It is a projection of the root's component tree and not the tree
// itself: Options is the shared, language and platform options flattened
// into the one record a build reads, which is what every consumer wants.
type Output struct {
	// Frozen says the checked package holds it, shared by every build
	// (FreezeShared). A build's copy is not.
	Frozen   bool `json:"-"`
	AST      *ast.VisualNode
	Lang     string
	Platform string
	Options  *StructLit
	// Run is the `@run` handler written on the platform's node, when the
	// platform declares one and the program wrote it: the process start,
	// wrapped. The build makes it the package's Run function, and RunPos
	// its RunPos.
	Run    *Func   `json:"-"`
	RunPos ast.Pos `json:"-"`
	// Name is the `#id` of the artifact this is the projection of, which
	// `--target` names; empty for a root written with no id.
	Name string `json:",omitempty"`
	// Node is the artifact the checked package body holds, and Host the host
	// in it whose content is what a build of this output renders: nil in a
	// build, whose body is that content. A `ui.app`'s has no Host.
	Node *NodeInst `json:"-"`
	Host *NodeInst `json:"-"`
	// Artifact is the artifact's declaration -- `go.main`, `html.site` --
	// whose body holds the commands `sngl run` and `sngl build` run
	// (`gen.run`, `gen.build`). A `ui.app`'s is the one its platform's
	// override writes, and nil where the override writes none: the
	// interpreter's.
	Artifact *Component `json:"-"`
	// Library says the artifact is `#[gen.name(…, library=true)]`: a build
	// of it has no entry.
	Library bool `json:",omitempty"`
}

// BuildBody is the statements a build of pkg for out renders. What is written
// beside the package's roots -- a timer, an effect, a C link -- is every
// build's, and a root is its own build's alone: an artifact stands for what
// its host holds, and a generic root is built as itself, the platform's
// override of it being the artifact and the host, which the build takes
// apart once it is the body (dissolveArtifacts). A build naming no output
// has the body less every root.
func BuildBody(pkg *Package, out *Output) []Stmt {
	roots := map[Stmt]bool{}
	for _, o := range pkg.Outputs {
		if o.Node != nil {
			roots[o.Node] = true
		}
	}
	if len(roots) == 0 {
		return pkg.Body
	}
	var body []Stmt
	for _, st := range pkg.Body {
		switch {
		case !roots[st]:
			body = append(body, st)
		case out == nil || st != Stmt(out.Node):
		case out.Host != nil:
			body = append(body, out.Host.Children...)
		default:
			body = append(body, st)
		}
	}
	return body
}

// CCalls is how a Go build calls a C declaration (Package.CCalls).
type CCalls int

const (
	// CCallsWrapper calls the Go wrapper `sngl tool cgogen` marks beside a
	// declaration (`#[go.native]` beside `#[c.native]`), and the declaration
	// itself through cgo where it has none.
	CCallsWrapper CCalls = iota
	// CCallsDirect calls every C declaration from the program through cgo,
	// whatever wrapper it has.
	CCallsDirect
	// CCallsPurego calls every C declaration through purego, opening the
	// library its c.link names: no cgo at all.
	CCallsPurego
)

// ReceiverParam is the surface name of the implicit method receiver (SNGL's
// `this`). The checker binds the desugared receiver under this name so that
// `this` written in a method body resolves to it. It is NOT reserved, so code
// must never use a name match to *identify* the synthetic receiver — test
// Param.Receiver instead (a user may legitimately declare `func f(this int)`).
const ReceiverParam = "this"

// Param is a resolved function or component parameter.
type Param struct {
	// Frozen says the declaration is a checked package's, shared by every
	// build (Freeze). A build reads its own through Of.
	Frozen  bool `json:"-"`
	Name    string
	Type    *Type
	Default Expr // nil if no default
	// Receiver marks a method's receiver: the first parameter a method
	// declared outside its type names, of that type or a `ref` to it, or the
	// one the checker prepends when desugaring a method written in a type's
	// body or a bare component func into top-level form. Codegen/interp/
	// lowering test this flag to recognize the receiver structurally, rather
	// than matching its name.
	Receiver bool
	// Ambient marks the receiver a method written in a struct's or enum's
	// body binds without declaring it, its body's `this`. It is the caller's
	// value, as a `ref` receiver is; one a declaration names is a copy unless
	// it is declared `ref[T]`.
	Ambient bool `json:",omitempty"`
	// Const is the `const` prefix: the argument is a compile-time value at
	// every call site, so a read of the parameter is one too (IsConst).
	Const bool `json:",omitempty"`
	// TwoWay marks the Param a two-way prop is read through in its
	// component's body. Type is what the prop refers to, and the source
	// writes the reference: `*value` is this parameter, `value` is `&value`.
	TwoWay bool `json:",omitempty"`
	// Event marks the Param an event is called through in its component's
	// body (Prop.IsEvent): a call of it is a raise, which Raised finds.
	Event bool `json:",omitempty"`
	// Context is the context whose value the parameter carries, where the
	// context lowering added it (`__ctx_<name>`); nil for one written. A
	// caller the lowering never sees -- a host calling an override -- hands
	// the value itself, and this says which context it is. Shared by every
	// clone, as CAlias is.
	Context *Context `json:"-"`
	// Variadic is a function's last parameter written `...T`. Its Type is
	// list[T]: the checker packs the positional arguments past the others
	// into a list literal at each call, so nothing after it sees anything
	// but an ordinary list argument.
	Variadic bool `json:",omitempty"`
	// Doc is the comment written on a declared function's parameter.
	Doc string `json:",omitempty"`
	// Transfer is what a native function does with the argument past the
	// call, written `#[retains]` or `#[moves]`.
	Transfer Transfer `json:",omitempty"`
	// CAlias is the `#[c.native]` alias the parameter's type was written as,
	// itself or as an option's element: `c.utf16`, `UINT`. Its type is
	// expanded where it is written, so this is what remembers that the
	// argument crosses as the C type the alias spells. The alias is shared
	// by every clone (ClonePackage): its mark may run after the parameter is
	// built, so the C type is read from it, not copied.
	CAlias *Alias `json:",omitempty"`
	// CContext marks the `void *` a `#[c.native]` function hands back to the
	// callback it takes, written `#[c.context]`. No caller passes it: the
	// translator does, from the closure the call converts.
	CContext bool `json:",omitempty"`
	// CRelease marks the parameter taking the function C calls with the
	// context once it is done with the callback, written `#[c.release]`:
	// GLib's GClosureNotify. No caller passes it either; the translator
	// hands over its function releasing the closure.
	CRelease bool `json:",omitempty"`
	// CFuncType is the C function-pointer type a callback or a release
	// parameter is, sngl:language/c's #[type]: what a language passing a function
	// of its own there casts it to, which its SNGL type does not say.
	CFuncType *CType `json:",omitempty"`
	// CStatic marks a callback C calls with no context, sngl:language/c's
	// #[static]: the argument names a function of a package, and the
	// translator hands C a function of its own that calls it.
	CStatic bool `json:",omitempty"`
	// CConvention is the calling convention of a static callback C calls
	// with one other than the platform's default, #[static(convention=…)]:
	// written as given into the definition of the function C is handed
	// (Win32's `CALLBACK`), which is then handed with no cast.
	CConvention string `json:",omitempty"`
	// COuts marks a static callback whose result C reads through the
	// pointers it hands the callback after its arguments, one for each
	// field of the struct it answers, sngl:language/c's #[outs].
	COuts bool `json:",omitempty"`
	// CFrees is the C function freeing the string C stores through a
	// `ref[string]` parameter, sngl:language/c's #[frees]: C is handed a pointer
	// to NULL, and what it stored is copied once it returns and freed.
	CFrees string `json:",omitempty"`
}

// CompilerPassed reports whether the translator, not a caller, passes p: a C
// callback's context or release.
func (p *Param) CompilerPassed() bool { return p.CContext || p.CRelease }

// Transfer is what a callee does with an owned argument once it returns.
type Transfer int

const (
	// TransferBorrow copies or reads the argument and keeps nothing.
	TransferBorrow Transfer = iota
	// TransferRetains keeps a pointer the caller still owns, so the value
	// lives as long as the node that made the call.
	TransferRetains
	// TransferMoves takes the value: the callee releases it, never the caller.
	TransferMoves
)

func (p *Param) SymName() string { return p.Name }
func (p *Param) SymType() *Type  { return p.Type }

// TypeParam is one generic parameter of a declaration. Default is what an
// argument list that stops short falls back to.
type TypeParam struct {
	Pos  ast.Pos `json:"-"`
	Name string
	// Constraint is what the declaration says a type bound to the parameter
	// must be: ir.TypAny, which says nothing, or a TypeConstraint naming what
	// it asks. A receiver's list restates names only and takes its
	// declaration's.
	Constraint *Type `json:"-"`
	Default    *Type `json:"-"`
}

// ParamName and ParamPos mirror ast.TypeParam's; see the note there.
func (p TypeParam) ParamName() string { return p.Name }
func (p TypeParam) ParamPos() ast.Pos { return p.Pos }

// StructDef is a resolved struct type declaration.
type StructDef struct {
	AST *ast.StructDef
	DeclInfo
	TypeParams []TypeParam // generic parameters, e.g. ["T"] for list[T], ["K","V"] for map[K,V]
	Fields     []*StructField
	// RecordOf is the data family this struct is the record of
	// (Component.Record), nil for any other.
	RecordOf Ref[*Component] `json:"-"`
	// Anon says the declaration was synthesized for an anonymous struct, one
	// per canonical field signature. It is an ordinary declaration in every
	// other respect — a backend emits it and a value names it — and this only
	// says the program never wrote the Name: a diagnostic and `sngl dump`
	// spell the type structurally rather than leaking the synthesized name.
	Anon bool `json:",omitempty"`
	// BodyOwner names the component or function whose body declared this type,
	// empty for a top-level one. Two bodies may each declare "Local" and the
	// two are distinct types, but both land in this one Package and the host
	// namespace is flat -- so passHoistBodyTypes renames the later one after
	// its owner.
	BodyOwner string `json:",omitempty"`
	// RefBox says lower.NoRef synthesized this struct to box a `ref` for a
	// language that has none: a value of it is a reference, which every copy
	// shares. A language whose struct is a value, as C's is, holds a box
	// through a pointer.
	RefBox bool `json:",omitempty"`
	// Counted says the box is one NoRef made for a `ref`, which every
	// holder of it shares: a language that gives memory back counts its
	// holders, and the last to let go gives it back with what it holds. A
	// record (a RefBox placement makes) is given back by its destroy
	// instead (Func.Frees).
	Counted bool `json:",omitempty"`
	// A declaration's members are looked up on the declaration, so this is
	// where every type's methods live — struct, enum, unit and component
	// alike.
	Methods map[string]*Func `json:"-"`
	// Release is the function `#[owned(release)]` names: a value of this type
	// is something the program must give back, and this is how.
	Release *Func `json:"-"`
	// Retain is the function `#[owned(release, retain=…)]` names, nil for a
	// type nothing counts: a value stored from another holder is passed
	// through it, and each holder then releases its own.
	Retain *Func `json:"-"`
	// InstanceOf and InstanceArgs are the generic struct this one is a copy
	// of and the type arguments it was copied at, as EnumDef's are: what lets
	// a later copying, after a body is spliced at bound types, find this one
	// rather than declaring the same instantiation twice.
	InstanceOf   *StructDef `json:"-"`
	InstanceArgs []*Type    `json:"-"`
	// Proto is the protobuf message the struct is, as `#[grpc.message]`
	// names it: `library.v1.Book`.
	Proto string `json:",omitempty"`
}

func (s *StructDef) SymName() string { return s.Name }

// FieldList is StructDef's half of Fielded. A declaration's members are looked
// up on the declaration, and a field is a member like a method is.
func (s *StructDef) FieldList() []*StructField { return s.Fields }

// IsExported reports whether the struct is part of its package's public API.
func (s *StructDef) IsExported() bool { return isExportedName(s.Name) }

func (s *StructDef) SymType() *Type {
	t := &Type{Kind: TypeStruct, Decl: SymRef(s)}
	if s.Foreign.Name != "" {
		t.Meta = s.Foreign.Name
	}
	return t
}

// StructField is a resolved field in a struct.
//
// Foreign.Name is the source-language field name (e.g. Go's "Decls" for SNGL
// "decls") when the field comes from a scheme import.
type StructField struct {
	// Frozen says the checked package holds it, shared by every build
	// (FreezeShared). A build's copy is not.
	Frozen  bool `json:"-"`
	Name    string
	Type    *Type
	Default Expr // nil if no default
	// DefaultWritten records that the declaration gave this field a default.
	// Normalize otherwise erases the distinction by filling every nil Default
	// with the type's zero, which a dump written back as source would then
	// spell as a default the declaration never wrote.
	DefaultWritten bool `json:",omitempty"`
	Foreign        `json:"Foreign,omitzero"`
	// JSON and HTTP are the field's name on the wire in each format, as
	// `#[json.identifier]` and `#[http.identifier]` give it; empty is the
	// field's own name (WireName). Only an encoder reads them: a field keeps
	// its SNGL name in the IR and on every host.
	JSON string `json:",omitempty"`
	HTTP string `json:",omitempty"`
	// Proto is the field's protobuf number and kind, as `#[grpc.field]`
	// gives them; a zero Number is a field the mark never numbered.
	Proto ProtoField `json:",omitzero"`
	// CAlias is the `#[c.native]` alias the field's type was written as, which
	// a C struct's field (StructDef.IsCStruct) crosses as: Param.CAlias's
	// rule, for the same reason.
	CAlias *Alias `json:",omitempty"`
}

// EnumDef is a resolved enum type declaration.
type EnumDef struct {
	AST *ast.EnumDef
	DeclInfo
	// TypeParams are what a member's payload may name, as a struct's fields
	// may: `enum Result[T any] { ok T, failed Failure }`.
	TypeParams []TypeParam `json:",omitempty"`
	Members    []*EnumMember
	BodyOwner  string           `json:",omitempty"` // see StructDef.BodyOwner
	Methods    map[string]*Func `json:"-"`
	// Format is the format the compiler declares for the enum, its member's
	// name, which a value has where the enum declares none (DefaultFormat).
	Format *Func `json:"-"`
	// InstanceOf and InstanceArgs are the generic enum this one is a copy of
	// and the type arguments it was copied at, on a target that copies a
	// generic per instantiation: what lets a later copying find this one
	// rather than declaring the same instantiation twice.
	InstanceOf   *EnumDef `json:"-"`
	InstanceArgs []*Type  `json:"-"`
}

func (e *EnumDef) SymName() string { return e.Name }
func (e *EnumDef) SymType() *Type  { return &Type{Kind: TypeEnum, Decl: SymRef(e)} }

// IsExported reports whether the enum is part of its package's public API.
func (e *EnumDef) IsExported() bool { return isExportedName(e.Name) }

// EnumMember is a single value in an enum. Payload is the type the member
// carries, nil for one that carries none; a member with a payload has no
// Value.
type EnumMember struct {
	// Frozen says the checked package holds it, shared by every build
	// (FreezeShared). A build's copy is not.
	Frozen  bool `json:"-"`
	Name    string
	Payload *Type `json:",omitempty"`
	Value   Expr  // nil for bare members
	// JSON is the member's name on the wire, as `#[json.identifier]` gives
	// it; empty is the member's own name.
	JSON string `json:",omitempty"`
	// Proto is the member's protobuf number, as `#[grpc.value]` gives it;
	// nil is its place among the members.
	Proto *int `json:",omitempty"`
	// Oneof is what `#[grpc.field]` says of a member of a payload enum a
	// message holds as a oneof: the field its payload is written as.
	Oneof ProtoField `json:",omitzero"`
}

// UnitDef is a resolved unit type declaration with conversion table.
type UnitDef struct {
	AST *ast.UnitDef
	DeclInfo
	Anon     bool `json:",omitempty"` // written in place; Name is the compiler's
	Suffixes []*UnitSuffix
	// Fields are the unit's members, looked up the way a struct's are: one per
	// base suffix, because a unit value is a magnitude per base and that is
	// what every backend emits it as. A single-base unit has none -- its value
	// is a plain number on every target, with nothing to select -- and
	// float(x)/int(x) is how the magnitude is read there.
	Fields    []*StructField
	BodyOwner string           `json:",omitempty"` // see StructDef.BodyOwner
	Methods   map[string]*Func `json:"-"`
	// Format is the format the compiler declares for the unit, a magnitude
	// per base, which a value has where the unit declares none
	// (DefaultFormat).
	Format *Func `json:"-"`
}

func (u *UnitDef) SymName() string           { return u.Name }
func (u *UnitDef) FieldList() []*StructField { return u.Fields }
func (u *UnitDef) SymType() *Type            { return &Type{Kind: TypeUnit, Decl: SymRef(u)} }

// IsExported reports whether the unit is part of its package's public API.
func (u *UnitDef) IsExported() bool { return isExportedName(u.Name) }

// UnitSuffix is a resolved suffix within a unit declaration.
type UnitSuffix struct {
	// Frozen says the checked package holds it, shared by every build
	// (FreezeShared). A build's copy is not.
	Frozen   bool `json:"-"`
	Name     string
	Factor   float64 // multiplier reducing this suffix into BaseName (1.0 for bases)
	BaseName string  // the base suffix this one reduces to (== Name when this *is* a base)
	Type     *Type   `json:",omitempty"` // what its base counts in; nil is float
}

// IsBase reports whether this suffix is itself a base of its unit
// (i.e. has no `= factor` clause).
func (s *UnitSuffix) IsBase() bool {
	return s != nil && s.BaseName == s.Name
}

// Diagnostic is a structured error or warning with position.
type Diagnostic struct {
	Pos      ast.Pos
	Msg      string
	Severity Severity
}

func (d Diagnostic) Error() string {
	if d.Pos.IsValid() {
		return d.Pos.String() + ": " + d.Msg
	}
	return d.Msg
}

//go:generate go tool stringer -type=Severity

// Severity classifies a diagnostic.
type Severity int

const (
	Error Severity = iota
	Warning
)

// Language is a Target for a registered language translator.
type Language interface {
	LanguageIdentifier() string
	Description() string // short one-line summary for reference docs
}

// Platform is a Target for a registered platform generator.
type Platform interface {
	PlatformIdentifier() string
	Description() string // short one-line summary for reference docs
}

// StaticTarget identifies the compile target by name.
type StaticTarget struct {
	Platform string
	Language string
}

// WildcardPattern implements ir.WildcardSymbol: a component carrying
// #[wildcard] answers to every name its pattern matches.
func (c *Component) WildcardPattern() string { return c.Wildcard }

// MergeSet is one field a generated __set_<Struct>_<field> writes: the
// struct value it is handed, with that field replaced.
type MergeSet struct {
	Struct *StructDef
	Field  string
}

// MergeSetName is the helper writing set's field.
func MergeSetName(set MergeSet) string {
	return "__set_" + set.Struct.Name + "_" + set.Field
}

// IsMavenCoord reports whether s is group:artifact:version, each part
// written.
func IsMavenCoord(s string) bool {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if strings.TrimSpace(p) == "" || strings.ContainsAny(p, " \t\"'()") {
			return false
		}
	}
	return true
}
