package checker

import (
	"cmp"
	"fmt"
	"io/fs"
	"iter"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/imports"
	"duckfam.us/sngl/ir"
	"duckfam.us/sngl/lib"
)

type Config struct {
	FS  fs.FS  // filesystem for resolving relative imports
	Dir string // OS directory for scheme imports
	// PkgPath is where the package being checked sits relative to FS's root,
	// so that a relative import it writes is rebased onto it before the
	// resolver reads it. Empty for the package the caller named.
	PkgPath   string
	IsMain    bool           // whether this is the program's own package, not a dependency
	Resolver  ImportResolver // import resolver (nil = no imports)
	Languages []ir.Language  // registered languages
	Platforms []ir.Platform  // registered platforms
	// Targets are the compile targets this check is for. A target's library
	// package is loaded as though the document had written
	// `import _ "sngl:platform/<it>"`, so its overrides are checked and its
	// failures are this build's. Empty is not "check nothing": the document's
	// own roots name targets too, and an explicit import of one
	// names it as well.
	Targets []ir.StaticTarget
	// TargetsComplete says Languages and Platforms are every target that
	// exists, not a subset this caller happens to have linked. Only a caller
	// that can say so may claim it, and it is what lets a root
	// naming a target nobody serves be reported as a misspelling rather than
	// accepted as one this check was not told about -- the answer a partial
	// registry cannot tell apart.
	TargetsComplete bool
	// Replaces maps local import paths to replacement URLs, supplied by an
	// outer (main) package. Entries here override any `=>` mapping declared
	// in the package being checked.
	Replaces map[string]string
	// Lowered says this document was printed from lowered IR rather than
	// written by anyone, so the rules about what a *program* may say do not
	// apply to it.
	//
	// One rule needs it today: a node's prop may not be assigned. That is a
	// statement about programs -- a prop is what the tree says it is -- and
	// the lowering's whole job is to turn it into the `__n0.value = expr` a
	// host actually runs. In IR the two are told apart by Var.Synthesized;
	// printed and re-parsed, `text #__n0(…)` is an ordinary node with an
	// ordinary id, and nothing in the text says which side of the pipeline
	// wrote it.
	//
	// So the caller says. Only a caller that lowered the IR itself can, which
	// is the round-trip tests and `sngl dump --stage lowered`; a program
	// reaching the checker through any other path is held to the rule.
	Lowered bool
	// LibSources substitutes the source of a library package, keyed by lib
	// path ("platform/teststub"). It exists for the in-test platform stubs,
	// which register a plugin with no lib/ directory behind it; production
	// callers leave it nil.
	LibSources map[string][]*ast.Document
	// PrivateLibrary checks against a library of the check's own rather than
	// the one every check in the process shares: for a caller that will write
	// what it checked, as a test comparing stripped IR does.
	PrivateLibrary bool
	// libs is the library-package cache this check shares with the nested
	// checks its imports start. Unexported: it is the compiler's own
	// bookkeeping, and a cache built against other platforms would hand this
	// check their declarations.
	libs *libCache
	// hold is the check chain's hold on libs, handed to a nested check.
	hold *libHold
	// visited is the stack of directory packages currently being checked,
	// shared with the nested checks so that a package importing itself back is
	// reported. Two files of one package importing the same sibling is not a
	// cycle, which is why entries are removed once the package is checked.
	visited map[string]bool
	// dirPkgs memoizes the directory packages this build has checked, keyed by
	// their path under FS. Checking one twice would give the build two
	// declarations of each of its types, and type identity is
	// per-declaration -- which reads as "cannot pass Op as Op" at the call
	// site where the two meet.
	dirPkgs map[string]*ir.Package
	// dirEntries is the kept entry behind each of dirPkgs, where it was kept.
	dirEntries map[string]*pkgEntry
	// report is filled in for the import that started this check: whether
	// its package may be kept (pkgEntry).
	report *nestedReport
	// inScheme says the check is of a scheme's package or a directory one
	// imports, whose FS is the scheme's and not the project's: its directory
	// imports are not kept.
	inScheme bool
	// generating is the stack of scheme imports whose plugin is running, so a
	// plugin whose output imports its own scheme again is a cycle rather than
	// a recursion.
	generating map[string]bool
	// generatedBy names the scheme import whose plugin wrote this package,
	// which has no directory for a relative import to be read from.
	generatedBy string
	// byLibrary says the plugin that wrote this package is the library's, so
	// what it wrote is library source in all but where it came from: it may
	// import the compiler's own tier, as the gir: scheme's widgets import
	// sngl:internal/marks for #[intrinsic]. A library plugin's own package
	// (libraryScheme) may too, for the build intrinsics its handler calls.
	byLibrary bool
	// noTargets says the package is checked against no target at all, rather
	// than against every target as a package naming none is: a library
	// plugin's package and what it writes are build tools and declarations,
	// with nothing a target overrides. Loading every target's package there
	// is not merely wasted -- sngl:platform/gtk4 imports gir:, so checking the
	// gir plugin's own package would load gtk4 and reach the plugin while it
	// is still being checked.
	noTargets bool
	// libraryScheme names the scheme of the library plugin this check is
	// loading: the one package that may declare a scheme the library ships.
	libraryScheme string
}

// visitedStack is the import stack a nested check inherits, or a fresh one for
// the package the caller named.
func (cfg *Config) visitedStack() map[string]bool {
	if cfg != nil && cfg.visited != nil {
		return cfg.visited
	}
	return map[string]bool{}
}

// generatingStack is the stack of running plugins a nested check inherits.
func (cfg *Config) generatingStack() map[string]bool {
	if cfg != nil && cfg.generating != nil {
		return cfg.generating
	}
	return map[string]bool{}
}

// dirPkgCache is the checked-package cache a nested check inherits, or a fresh
// one for the package the caller named.
func (cfg *Config) dirPkgCache() map[string]*ir.Package {
	if cfg != nil && cfg.dirPkgs != nil {
		return cfg.dirPkgs
	}
	return map[string]*ir.Package{}
}

// dirEntryCache is dirPkgCache's kept entries.
func (cfg *Config) dirEntryCache() map[string]*pkgEntry {
	if cfg != nil && cfg.dirEntries != nil {
		return cfg.dirEntries
	}
	return map[string]*pkgEntry{}
}

// libCache holds the library packages one build has loaded. It is shared with
// the nested checks an import starts, so a declaration of sngl:ui is the
// same *ir.Component in every package of the build — a platform extension is
// attached to that one declaration, and type identity is per-declaration.
type libCache struct {
	pkgs    map[string]*ir.Package
	loading map[string]bool
	// extended records which target packages' `component sngl.X` overrides
	// have been merged into these packages, keyed by lib path. Sharing the
	// packages means sharing the components the bodies attach to, so merging
	// the same one twice would report every override as a duplicate platform
	// block.
	extended map[string]bool
	// rendersByName records the library components a target package marks
	// with an empty parens form -- android's `component ui.select()` -- which
	// say its own codegen renders the component by name rather than through
	// an override body. Keyed by the target package's lib path, such as
	// "platform/android". The marker is that target's implementation, and
	// reportBodylessLibComponents reads it as one.
	rendersByName map[string]map[*ir.Component]bool
	// roles records the declaration each #[builtin] kind named in library
	// source. A mark binds its declaration to the checker that registered it,
	// but the packages are shared: a nested check reaches them from the cache
	// with nothing to register, so it takes the same references from here.
	roles map[ir.BuiltinKind]ir.Symbol
	// macroSigs records the macro declarations whose parameter types have
	// been resolved; see resolveMacroSig.
	macroSigs map[*ir.Func]bool
	// schemes holds the library's plugins this build has loaded, by scheme;
	// nil for one the library ships but that failed to load.
	schemes map[string]*ir.Scheme
	// builtins is what this library says to a phase holding no scope: its
	// list, map, datetime and duration declarations and its intrinsics. The
	// checker reads it here rather than from ir.Published, which holds
	// whatever load registered last.
	builtins *ir.Builtins
	// mu is held for reading by every check on the cache and for writing by
	// a load (libHold).
	mu sync.RWMutex
	// loaded says a load has added to the cache since it was last frozen.
	loaded bool
	// diags is what each load reported, by package, for the checks that
	// find it loaded (replayLoad).
	diags map[string][]ir.Diagnostic
	// key is the cache's in processLibs, empty for one it does not hold.
	key string
	// shared says more than one check reads the cache at once: the process's
	// own, or a SharedLibrary. What such a cache publishes carries the builds'
	// marks before another check can reach it (sweep).
	shared bool
	// decls is what the library's loads recorded about its declarations.
	decls declTables
	// targets is every override a library package in the cache declares of a
	// declaration another package owns, as of its last load. It is replaced,
	// never written in place (publish), so a check may keep the one it read.
	targets ir.Overlay
	// pkgEntries is the directory and scheme packages checked against this
	// library that later checks may use, by entryKey. Checks store them while
	// holding mu only for reading, so they have a lock of their own.
	pkgMu      sync.Mutex
	pkgEntries map[string]*pkgEntry
	// Shared for the same reason `extended` is: the packages are shared, so a
	// later check must re-bind the same symbol rather than a second one, which
	// Declare would rightly call a redeclaration.
}

// libCache returns the library-package cache a check runs against: the one an
// outer check handed down, or a new one.
func (cfg *Config) libCache() *libCache {
	if cfg != nil && cfg.libs != nil {
		return cfg.libs
	}
	if shared := sharedLibCache(cfg); shared != nil {
		return shared
	}
	return newLibCache()
}

func newLibCache() *libCache {
	return &libCache{pkgs: map[string]*ir.Package{}, loading: map[string]bool{}, extended: map[string]bool{}, rendersByName: map[string]map[*ir.Component]bool{}, roles: map[ir.BuiltinKind]ir.Symbol{}, macroSigs: map[*ir.Func]bool{}, schemes: map[string]*ir.Scheme{}, builtins: ir.NewBuiltins(), diags: map[string][]ir.Diagnostic{}}
}

type ImportResolver interface {
	// Resolve resolves a directory import to parsed AST documents.
	Resolve(fsys fs.FS, importPath string) ([]*ast.Document, error)

	// ResolveScheme resolves a scheme-based import to native (language-level)
	// declarations (e.g. go:pkg/path).
	ResolveScheme(scheme, uri, dir string) (*ir.NativeImport, error)

	// ResolveSchemeFS resolves a scheme-based import to a set of SNGL .sngl
	// documents plus the filesystem they were read from. Used by FS schemes
	// like git:// that vend remote SNGL packages. Returns (nil, nil, nil) when
	// the scheme is not FS-registered — callers should then try ResolveScheme.
	// The returned subFS is rooted at the package's cache directory so that
	// transitive imports inside the package resolve against it.
	ResolveSchemeFS(scheme, uri, dir string) (docs []*ast.Document, subFS fs.FS, err error)
}

// Check type-checks one parsed document. A document whose statements came from
// several files is a package of those files -- which is what the CLI hands in,
// having merged a directory into one document -- so it is split back apart and
// checked as one.
func Check(doc *ast.Document, cfg *Config) (*ir.Package, []ir.Diagnostic) {
	return CheckPackage(splitByFile(doc), cfg)
}

// splitByFile groups a document's statements by the file they were parsed
// from, preserving order. A statement with no position joins the group being
// built, so a synthesized declaration stays with its neighbors.
func splitByFile(doc *ast.Document) []*ast.Document {
	var out []*ast.Document
	cur, curFile := (*ast.Document)(nil), ""
	for _, stmt := range doc.Stmts {
		file := ""
		if p := stmt.StmtPos(); p != nil {
			file = p.File
		}
		if cur == nil || (file != "" && file != curFile) {
			cur = &ast.Document{BlankLines: doc.BlankLines}
			out = append(out, cur)
			curFile = file
		}
		cur.Stmts = append(cur.Stmts, stmt)
	}
	if len(out) <= 1 {
		// One file: hand back the document itself, so callers holding it (the
		// mark scope, the formatter) keep the identity they parsed.
		return []*ast.Document{doc}
	}
	return out
}

// CheckPackage type-checks a package's documents together.
//
// A package is one declaration set however many files it is written in, so a
// type annotated in one file may name a type declared in a sibling: pass1
// registers every document's declarations before pass2 resolves any of them.
// Checking the files one at a time instead resolved each without its siblings
// in scope, which reached users as "unknown type" on a name the package
// plainly declares.
//
// Imports stay the file's own: the alias in `import draw "sngl:ui/draw"` binds
// where it is written and nowhere else.
func CheckPackage(docs []*ast.Document, cfg *Config) (*ir.Package, []ir.Diagnostic) {
	c := newChecker(docs, cfg)
	defer c.endHold()
	c.pass1()
	// A program's own overrides resolve after pass1: an override may be
	// written above the declaration it overrides, and may name a component
	// this file declares further down.
	c.collectUserOverrides()
	c.collectFuncOverrides()
	// The program's overrides of library components, after its pass1 so that
	// a body resolves the program's own declarations. A target package's are
	// checked as it loads (mergeTargetExtensions).
	c.checkPendingExtensions()
	c.pass2()
	// After pass2: an override body is checked against the base's signature,
	// which pass2 has finished resolving, and may name anything the program
	// declares.
	c.checkPendingFuncOverrides()
	c.reportUntakenTriggers("")
	c.verifyRefCoercions(c.pkg)
	c.analyzeErrors()
	c.analyzeAsync()
	_, c.held = analyzePointsTo(c.pkg)
	// A slot colored async makes a call through it async, which may make
	// another function async and so color another slot.
	for {
		c.analyzeAsyncWithPointsTo()
		if !colorAsyncSlots(c.pkg.PointsTo, c.held) {
			break
		}
		c.analyzeAsync()
	}
	c.checkAsyncRules()
	c.held.forget(c.pkg.PointsTo)
	c.checkOwnedDerived()
	c.checkRetainsOutsideNode()
	c.checkCDeclarations(c.pkg)
	c.pkg.Symbols = c.symtab
	// Last, because it needs every lib package loaded and every target's
	// overrides merged.
	c.reportBodylessLibComponents()
	c.collectApps()
	c.reportTargetNames()
	c.reportEmitterPlacement()
	c.reportHandleCallDefaults()
	c.reportUnresolvedSchemes()
	c.pkg.Targets = c.libs.targets
	ir.Normalize(c.pkg)
	if r := c.cfg.nestedReport(); r != nil {
		r.uncacheable = c.uncacheable || len(c.diags) > 0
		r.deps = c.deps
		r.libKeys = c.libKeys
	}
	return c.pkg, c.diags
}

type checker struct {
	held *heldFuncs
	// defaultsResolving is each struct type parameter whose default is
	// being resolved (typeParamDefault), so one that names its own struct
	// is reported rather than resolved forever.
	defaultsResolving map[*ast.TypeParam]bool
	// typeOperand lets the next identifier inferIdent reads name a type.
	typeOperand bool
	// handleLocals is the read of a node by `#id` each local holding one was
	// initialized with (readsHandleLocal).
	handleLocals map[*ir.Var]ir.Expr
	// formatBuilders is the function buildInterpolation declared for each
	// string it writes with a builder, and formatBuilderCount how many it has
	// named.
	formatBuilders     map[*ast.InterpolationExpr]*ir.Func
	formatBuilderCount int
	// ownArgsID is the `#id` of the node whose props are being checked, which
	// they cannot read (lookupValue).
	ownArgsID string
	// codecReported is the calls checkCodecCall has refused, since a
	// component body is read twice.
	codecReported map[ast.Pos]bool
	// anyWritten collects where `any` is written as a type while a marked
	// declaration is typed (holdAny), nil otherwise.
	anyWritten *[]ast.Pos
	// askedEmpty memoizes slotsAskedEmpty per component.
	askedEmpty map[*ir.Component]map[*ir.SlotDecl]bool
	// refBindable is the plain element variables of loops over an addressable
	// list, which `&` could have bound to write the element.
	refBindable map[*ir.LoopVar]bool

	// refLoopList is the symbol rooting the list each `&` loop variable is
	// bound into (refRoot).
	refLoopList map[*ir.LoopVar]ir.Symbol
	// decls is what this check records about the program's declarations; a
	// library's are on its libCache (tables).
	decls declTables

	// docs is the package being checked: every file of it, registered as one
	// declaration set. doc is whichever one is being registered or checked
	// right now.
	doc  *ast.Document
	docs []*ast.Document
	cfg  *Config

	// fileScopes holds one scope per file, carrying that file's imports and
	// nothing else. It sits between the package scope and the stdlib, so a
	// declaration still shadows a dot-imported name while an alias one file
	// binds stays invisible to its siblings. `enterFile` swaps which one the
	// package scope's parent is; `importScope` is where an import binds.
	fileScopes map[*ast.Document]*ir.Scope
	// fileScopesByName resolves a declaration back to its file in pass2, where
	// the work is driven by the package's declarations rather than by its
	// files.
	fileScopesByName map[string]*ir.Scope
	// overrideFile says which file an installed override's body came from.
	overrideFile overrideFile
	// installedOverride is the copy of overriddenBase an override's body is
	// checked on, user or library. Its helpers go in the copy's method table,
	// and not among the program's additions.
	installedOverride, overriddenBase *ir.Component
	// addedOverrideAt is where the program wrote each of its overrides: an
	// override of another package's declaration is reported there, since the
	// declaration is not the program's.
	addedOverrideAt map[addedOverride]ast.Pos
	// pendingMarks queues the marks pass1 meets while it is still
	// registering declarations, and the checks that read them (afterMarks),
	// so every macro a mark may name is registered by the time one runs.
	// Non-nil only for that window.
	pendingMarks *[]pendingMark
	// protocols are the #[gen.protocol] functions this package's marks
	// named, bound to their components once every mark has run.
	protocols []protocolMark
	// ownedMarks are the #[owned] marks whose release is still to be judged.
	ownedMarks []ownedMark

	// curFileScope is the file whose imports are in scope, or nil outside any
	// file (loading a library, checking synthesized IR).
	curFileScope *ir.Scope
	// fileTopLevel keeps each file's `topLevel` map across the several passes
	// pass1 makes over the package.
	fileTopLevel map[*ast.Document]map[string]topLevelBinding

	pkg    *ir.Package
	diags  []ir.Diagnostic
	scope  *ir.Scope
	symtab *ir.SymbolTable

	// refCoercions are the call sites that handed a plain T to a ref[T]
	// parameter; see verifyRefCoercions for why the callee is held to its half
	// of the bargain only once every body has been checked.
	refCoercions []refCoercion

	// entryScopes holds, per population being checked, the names it bound to
	// its slot's component entries. An insertion resolves against them before
	// the component's own slots, innermost first.
	entryScopes []map[string]*ir.SlotDecl

	// Unit suffix reverse lookup.

	// bodyComps is every component declared inside a body, in registration
	// order. Interim, for the #198 collision report only.
	bodyComps []*ir.Component

	// bodyChecked is the components whose body pass2 has already walked. A
	// body may register another as it is checked, so the walk is resumable.
	bodyChecked map[*ir.Component]bool
	// propDefaultsChecked is each component whose prop defaults are checked,
	// ahead of its body where a call site above it needs their types.
	propDefaultsChecked map[*ir.Component]bool
	// selfMarks and componentMarks are what #[kt.self] and
	// #[android.component] said, held for checkHostClass to pair.
	selfMarks       map[*ir.Var]selfMark
	untrackedLocals []*ir.Var
	componentMarks  map[*ir.Component]componentMark
	// ktOverrides is where each func's #[kt.override] was written, held for
	// checkKtOverrides to report at.
	ktOverrides map[*ir.Func]ast.Pos
	// afterPropDefaults is what waits on a prop's type that only its default
	// gives: an override's restatement of it, held to it once it is known.
	afterPropDefaults []func()
	// lateOverrides is a program's overrides of a declaration the program
	// also wrote, which checkBodyOnce checks after that declaration's body.
	lateOverrides map[*ir.Component][]pendingExtension

	// inferring is the stack of functions whose return type is being inferred,
	// so a body that calls itself is reported rather than recurring.
	inferring map[*ir.Func]bool
	// uninferable holds each function whose body calls itself before its
	// return type is known. Found inside an inference whose diagnostics are
	// rolled back, so the function's own check reports it.
	uninferable map[*ir.Func]bool

	// Import cycle detection: the stack of directory packages being checked.
	visited map[string]bool
	// dirPkgs is the build's checked-package cache, shared with every nested
	// check so that one directory yields one set of declarations.
	dirPkgs    map[string]*ir.Package
	dirEntries map[string]*pkgEntry
	// uncacheable says this package imported something a kept entry could
	// not tell was unchanged, and deps is the kept entries it imported.
	uncacheable bool
	deps        []*pkgEntry
	// libKeys is every library load the check reached (pkgEntry.libKeys).
	libKeys []string
	// generating is Config.generating, shared with every nested check.
	generating map[string]bool

	// deferred holds the imports whose scheme nothing built in serves, until
	// the schemes the package's other imports bring are known; unresolved is
	// what the second phase left, reported once the package's own schemes
	// are (see schemes.go). resolvingDeferred is set while one of them is
	// registered, and unresolvedImport while one is bound with no package.
	deferred          []deferredImport
	unresolved        []deferredImport
	resolvingDeferred bool
	unresolvedImport  bool
	// schemeClashes is each scheme already reported as a second declaration
	// of a name.
	schemeClashes map[*ir.Scheme]bool
	// importCycle is set when an import of this package closed a cycle: the
	// scheme an import is left waiting for is then that cycle's, and is not
	// reported a second time.
	importCycle bool
	// genSchemes holds each gen.scheme written at the root of a file,
	// recorded in pass1 and checked in pass2.
	genSchemes []*ast.VisualNode
	// cLinks holds each c.link written at the root of a file, likewise.
	cLinks []*ast.VisualNode

	// foreign marks declarations that arrived from another package, so their
	// unexported members stay private to it.
	foreign map[ir.Symbol]bool

	// topLevel records every name bound at file scope and how it got there,
	// so two bindings of one name are reported instead of silently resolving
	// by declaration order. Reset per file: an alias is one file's.
	topLevel map[string]topLevelBinding

	// pkgDecls is where each name this package declares was declared, since a
	// declaration is package-wide while topLevel is per file. Per declaration
	// set: enterPackage clears it for a library loading mid-pass1 and puts the
	// program's back.
	pkgDecls map[string]ast.Pos

	// Effective replace map for this package: outer overrides layered over
	// this package's own `import "p" => "url"` declarations. Populated at the
	// start of pass1 before any import is resolved.
	replaces map[string]string

	// targets is what this check is building for: what the caller named, or --
	// when it named nothing -- what this document's own roots
	// declare. Resolved once because three things read it and they have to
	// agree: which target packages load, which `platform` blocks are checked,
	// and what a nested check inherits. An imported document declares no
	// root of its own, so it can only inherit.
	targets []ir.StaticTarget

	// Current function return type (for return stmt checking).
	returnType *ir.Type
	// The function being checked is a declared one with a block body and no
	// return type, where a lambda's unwritten one is inferred from its returns.
	returnsNothing bool

	// Expected type for the expression currently being checked.
	// When set to an enum type, bare enum member names resolve automatically.
	expected *ir.Type

	// nativeValues checks encoded native-language values rather than SNGL
	// source: a struct literal takes its declaration from the expected type
	// and names its fields as the source language does. Set only by
	// CheckNativeValue.
	nativeValues bool

	// nativeTypes resolves the foreign declaration an encoded value names.
	nativeTypes ir.NativeDecls

	// Current component (for event validation).
	currentComponent *ir.Component
	// componentScope is the scope checkComponentBody pushed for
	// currentComponent's body: what is bound below it -- a loop variable, a
	// population's parameter, a local -- is the view's own and shadows a slot
	// of the same name (slotShadowed).
	componentScope *ir.Scope
	// funcDepth is non-zero while a function or handler body is being checked.
	// A slot insertion renders where it is written, so one reaching a func body
	// has nowhere to project and is reported rather than built. It is also
	// what says a statement is *not* in a view body, which is where a loop
	// that iterates nothing -- a condition or a forever loop -- is refused.
	funcDepth int
	// once says the block being checked is there exactly once while the
	// program runs, and onceNext that the next one will be: the program's
	// body, and the children written bare in one, which render exactly once.
	once, onceNext bool
	// programDecl is the declaration in such a block whose marks are running.
	programDecl ir.Symbol
	// goExports are the names #[go.export] marks have taken, each by the
	// declaration that took it: a body checked again takes its own again.
	goExports   map[string]markTarget
	viewSpreads []viewSpread
	// prelude is where an imperative block takes the statements written ahead
	// of the one being checked -- a match's subject, bound once -- and nil
	// where there is no such place (preludeFor, noPrelude).
	prelude *[]ir.Stmt
	// matchSeq numbers the locals a match binds its subject to, within the
	// outermost imperative body being checked (enterFuncBody).
	matchSeq int
	// matchSubjects are the match subjects read once per arm, judged once
	// purity is known (reportImpureMatchSubjects).
	matchSubjects []viewSpread
	// matchBinds are the names `match var` gives where the arm reads off the
	// subject in place of a local, so they may not be written (match.go's
	// matchBind).
	matchBinds map[*ir.Var]bool
	// stmtCall is the call a call statement is about to check: the one call
	// whose @error handler has a statement to be attached to.
	stmtCall *ast.CallExpr
	// loopDepth is the number of `for` bodies enclosing the statement being
	// checked, and what `break` and `continue` require one of. It resets at
	// every imperative-body boundary (enterFuncBody): a lambda written inside
	// a loop body cannot escape the loop it was written in.
	loopDepth int

	// genInputs holds each `cache.inputs` directive written at the root of a
	// file, recorded in pass1 and checked in pass2 (see genInputs.go).
	genInputs []*ast.VisualNode

	// pendingPkgBody holds the statements written at the package's top level,
	// collected in pass1 and checked in pass2. They cannot be checked where
	// they are found: they read vars and instantiate components that pass1 is
	// still registering.
	pendingPkgBody []ast.Stmt

	// synthTargets are the stand-in nodes minted for targets this check has no
	// registry for, keyed by tier URI so one name is one declaration.
	synthTargets map[string]*ir.Component

	// The two `sngl:build` tree kinds, resolved once.
	langFamily     *ir.Component
	platformFamily *ir.Component
	buildTreesSet  bool

	// stdlibPkg is the loaded standard library, bound as a namespace by an
	// `import <alias> "sngl:ui"` and flattened by the dot form.
	stdlibPkg *ir.Package
	// libs memoizes loaded sngl:<name> packages and guards against a cycle
	// among them. Shared with the checks this one's imports start.
	libs *libCache
	hold *libHold
	// endHold ends the check's hold on libs, taken as it is built.
	endHold  func()
	libDepth int
	// markAliases and markDotPkgs resolve the package a #[...] mark names,
	// for the documents whose declarations are being registered. A lib load
	// swaps them for its own (setMarkScope): an alias binds a macro package
	// the way it binds any other imported name.
	markAliases map[string]imports.ImportRef
	markDotPkgs []string
	// libLoadPkg is the library package currently loading, and the owner of
	// any import registered while it does. nil outside a lib load.
	libLoadPkg *ir.Package
	// overrideOwner is the target package whose overrides mergeTargetExtensions
	// is recording, which owns them: they are reserved before its load is
	// entered, while declPkg is still the program.
	overrideOwner *ir.Package
	// adoptedContexts is the library packages whose contexts this check has
	// put on its own list (adoptLibContexts).
	adoptedContexts map[*ir.Package]bool
	// libImportScope is where an import registered while a library package
	// loads binds its namespace, and where a dot import lifts into. It sits
	// above the package's own root, so what the package imports is reachable
	// while it loads without becoming part of what it exports.
	libImportScope *ir.Scope
	// libPkgName is the URI of the lib package currently being loaded, stamped
	// onto every declaration it builds as that declaration's identity (see
	// ir.StructDef.Pkg). Saved and restored around each load, because a lib
	// package's import of another nests one load inside the other.
	libPkgName string
	// macroStruct is sngl:internal/ir's `Macro`, the return type that makes a
	// declared function a macro. Held as the declaration rather than the name
	// because type identity is per-declaration.
	macroStruct *ir.StructDef

	// builtinPkg is sngl:builtin, registered ambiently into every file.
	builtinPkg *ir.Package

	// stdlibScope is the scope holding stdlib declarations, between the base
	// scope and the user root. Platform-extension bodies are checked against it
	// so compiler-internal source cannot be captured by user declarations.
	stdlibScope *ir.Scope

	// boundaryComp is the #[builtin("errorBoundary")] component. Held for the
	// payload its @error declares, which is the type every @error handler in
	// the program defaults its parameter to -- the boundary defines the
	// channel, so its declaration is where the payload is written down.
	boundaryComp *ir.Component
	// handleCount is the outermost scope a counted node handle was reached
	// through, for the diagnostic reportCountedHandleRead writes.
	handleCount map[*ir.Var]nodeCount
	// nestedFuncs is the ir.Func built for each `func` written as a statement,
	// keyed by its declaration. An enclosing body is checked more than once
	// (preCheckComponentMethods, then checkComponentBody).
	nestedFuncs map[*ast.FuncDef]*ir.Func
	// nestedSigDiags is what building each of those reported about its
	// signature. The pre-pass that builds one discards its diagnostics, and
	// the pass after it reuses the build, so checkNestedFunc says them again.
	nestedSigDiags map[*ast.FuncDef][]ir.Diagnostic
	// nestedOrder is that set in declaration order, so renameNestedFuncs
	// reads an enclosing name that is already renamed and two bodies never
	// swap suffixes between runs.
	nestedOrder []nestedFunc
	// currentFunc is the function body being checked, and funcOuterScope the
	// scope it was entered from. A nested func is checked against the latter:
	// the hoist gives it no closure, so the enclosing params and locals must
	// not resolve from inside it. It is also the body a type declared
	// mid-statement is scoped to (bodyOwnerName).
	currentFunc    *ir.Func
	funcOuterScope *ir.Scope
	// nestedScope holds the funcs the body being checked has hoisted so far,
	// chained on funcOuterScope. See checkNestedFunc.
	nestedScope *ir.Scope
	// nestedHidden is the scope a nested func body is being checked *instead*
	// of, so captureHint can tell a name the enclosing function declared from
	// one nobody did.
	nestedHidden *ir.Scope
	// inferFamilies are the declarations that named no family in their return
	// position, awaiting the fixed point that reads one off their bodies.
	// treeChecks are the membership checks that wait for it: a family a
	// declaration has not settled on yet reads as none, and a check against
	// none passes in silence.
	inferFamilies []*ir.Component
	treeChecks    []func()
	// familyMembers are the members of a family that declares props, held to
	// declaring each once the package's components are registered.
	familyMembers []*ir.Component
	// specOrigin is the declaration each call-site specialization was copied
	// from. A copy taken before the fixed point ran holds no family, so the
	// answer is carried across to it once there is one.
	specOrigin map[*ir.Component]*ir.Component
	// specArgs is what each call-site specialization bound its declaration's
	// type parameters to, in declaration order: the type arguments a handle
	// to that node carries.
	specArgs map[*ir.Component][]*ir.Type
	// specPinned is what a specialization's props pinned, before defaults:
	// what bindFromChildren leaves as it is.
	specPinned map[*ir.Component]map[string]*ir.Type

	// callTypeArgs holds the type arguments written at a call,
	// `first[int](xs)`, for the generic declaration the call reaches to bind
	// (instantiatedCall).
	callTypeArgs map[*ast.CallExpr]*writtenTypeArgs
	// handleArgs is the type arguments each handle a component body declares
	// was bound, for a select reaching it from outside: `c.pkg` is the
	// `page[Pkg]` its call site made it.
	handleArgs map[handleKey][]*ir.Type
	// entryOrigin is the declared entry each specialized slot entry was
	// copied from, and entrySpec the specialization an insertion of one was
	// checked against. An insertion carries the declared entry past the
	// checker, so the tree check deferred for it reads the copy from here.
	entryOrigin map[*ir.SlotDecl]*ir.SlotDecl
	entrySpec   map[*ir.SlotInst]*ir.SlotDecl

	// rootFamily is the #[builtin("familyRoot")] tree, sngl:builtin's `root`. The
	// package body is checked against it, which is the whole of what makes a
	// an artifact and a `ui.app` top-level: no syntactic rule names them.
	rootFamily *ir.Component
	// surfaceFamily is `sngl:ui`'s `surface`, what a host shows, and
	// programFamily `sngl:build`'s `program`, what an artifact holds.
	surfaceFamily *ir.Component
	programFamily *ir.Component
	// apps are the generic roots the package body holds, projected once the
	// platforms' overrides are known (collectApps).
	apps []*ir.NodeInst
	// applicationComp is sngl:builtin's `_application`, the #[builtin
	// ("application")] the package body's nodes attach to.
	applicationComp *ir.Component
	// familyPosition is non-zero while a return position or a slot's content
	// resolves, where a data family's name is the family rather than its
	// record (dataRecord).
	familyPosition int
	// dataPopulation is non-zero while a data slot's population is checked,
	// where inserting another data slot forwards it rather than rendering.
	dataPopulation int
	// dataMember is the type of the records the data slot whose population
	// is being checked takes, `column[move]` in a `table[move]`: a member
	// written there binds the family's parameters as the slot does, where
	// nothing of its own would -- a column's cell is handed the table's row.
	dataMember *ir.Type

	// durationUnit is the #[builtin("duration")] unit. Held so the type can be
	// registered for phases that have no scope — see ir.DurationType.
	durationUnit *ir.UnitDef

	// userOverrides and userFuncOverrides are the program's own
	// `X[target]` declarations, merged after pass1 by collectUserOverrides.
	userOverrides        []*ast.ComponentDecl
	userFuncOverrides    []*ast.FuncDef
	pendingFuncOverrides []pendingFuncOverride
	// pendingTriggers are the overrides of an event collected so far, each
	// taken by the override of its component it is a method of.
	pendingTriggers []*pendingTrigger
	// overrideAt is the override whose body checkComponentBody is reading, or
	// the zero Pos while it reads a declaration's own.
	overrideAt ast.Pos

	// The predeclared constants, bound by collectBuiltins. Held so a second
	// declaration of the same kind is an error rather than a silent
	// overwrite; resolution itself goes through the scope chain like any
	// other name.
	nullConst     *ir.Var
	platformConst *ir.Var

	// Cached platform scopes built from Platform.Package() docs.
	platformScopeCache map[string]*ir.Scope

	// Platform extension bodies enqueued by mergePlatformExtensions for IR
	// check after user pass1 (so platform-body identifiers can resolve against
	// the full user scope chain). Each entry produces one
	// stdComp.PlatformOverrides[platformName] = checkedIRBody mapping.
	pendingExtensions []pendingExtension

	// Flow narrowing of option[T] after a null test. narrowed holds the facts
	// current at the statement being checked, narrowUsed says which of them a
	// read actually went through, and narrowChecks defers the soundness
	// question to after the purity fixed point. noNarrow suspends the rewrite
	// where an lvalue is being checked. See narrow.go.
	narrowed     map[narrowKey]narrowFact
	narrowUsed   map[narrowKey]bool
	narrowChecks []narrowCheck
	noNarrow     int
	// untilAssigned is what a `for` head's null test establishes, which the
	// loop's body takes as it starts and holds until it assigns the value
	// (checkBlockScoped).
	untilAssigned map[narrowKey]narrowFact

	// Deferred const(expr) assertions. Const-ness can depend on function
	// purity, which is only assigned after all bodies are checked, so the
	// assertions are run in a final pass.
	constAsserts []constAssertion
	// Arguments bound to a const parameter or prop, judged with the
	// assertions above. See constparams.go.
	constArgs []constArg

	// loopIter is what each loop variable's loop iterates over, for the const
	// props that may read one (loopConst).
	loopIter map[*ir.LoopVar]ir.Expr
	// defaultMatches are the defaults a type's method was measured against a
	// constraint's by, judged once every body's defaults are checked.
	defaultMatches []func()
	// aliasing is the aliases whose constraint is being resolved, which one
	// naming itself meets again (aliasConstraint).
	aliasing map[*ir.Alias]aliasState
	// measuredAt is where the type being measured against a constraint was
	// bound, for a diagnostic reported later (matchDefaults).
	measuredAt ast.Pos
	// Nodes populating a const slot, whose populations are held to the const
	// render rule at the same moment. See constcomponents.go.
	constSlotNodes []*ir.NodeInst

	// pendingConstInits holds top-level const initializers whose names are
	// registered as shells in pass1 but whose values are checked in a
	// sub-pass after every const shell (and func) is registered, so a const
	// may forward-reference another const or use a bare enum member.
	pendingConstInits []pendingConstInit

	// pendingInits holds pass1's other initializers -- a package var's, a
	// context's default -- in the order written, checked once every
	// declaration is registered and marked (checkPendingInits). An
	// initializer is an expression, and an expression reads what marks say
	// about the declarations it names: that a struct is a host pointer no
	// literal builds, that a func is unusable. Nil outside pass1's
	// registration, where an initializer is checked as it is reached.
	pendingInits *[]pendingInit
}

// pendingInit is one initializer pass1 registered and did not check: the
// position it was written at, which says which file's imports it reads, and
// the check.
type pendingInit struct {
	pos   ast.Pos
	check func()
}

// constAssertion captures a const(expr) use site and the IR expression to
// validate once purity analysis has populated func purities.
type constAssertion struct {
	pos     ast.Pos
	operand ir.Expr
}

// pendingConstInit is a top-level const spec whose value check is deferred to
// checkPendingConstInits (after all shells are registered).
type pendingConstInit struct {
	decl *ast.ConstDecl
	spec ast.VarSpec
	typ  *ir.Type
	vars []*ir.Var
}

func newChecker(docs []*ast.Document, cfg *Config) *checker {
	symtab := NewSymbolTable()
	c := &checker{
		doc:           firstDoc(docs),
		docs:          docs,
		cfg:           cfg,
		pkg:           &ir.Package{Library: cfg.byLibrary, LiftedCaptures: map[*ir.Func]map[ir.Symbol]string{}, AddressedVars: map[*ir.Var]bool{}},
		symtab:        symtab,
		scope:         symtab.Root,
		visited:       cfg.visitedStack(),
		dirPkgs:       cfg.dirPkgCache(),
		dirEntries:    cfg.dirEntryCache(),
		libs:          cfg.libCache(),
		generating:    cfg.generatingStack(),
		schemeClashes: map[*ir.Scheme]bool{},
	}
	if cfg.FS != nil {
		fsys, dir := cfg.FS, cfg.PkgPath
		c.pkg.ReadBeside = func(name string) ([]byte, error) {
			_, data, err := readBeside(fsys, dir, name, "file")
			return data, err
		}
	}
	c.hold = cfg.libHold(c.libs)
	c.endHold = c.hold.check()
	defer func() {
		if r := recover(); r != nil {
			c.endHold()
			panic(r)
		}
	}()
	// Allocated before the library loads, because those now run the same
	// pass1 a program's package does, and pass1 enters a file per document.
	c.fileScopes = make(map[*ast.Document]*ir.Scope, len(docs))
	c.fileScopesByName = make(map[string]*ir.Scope, len(docs))
	c.fileTopLevel = make(map[*ast.Document]map[string]topLevelBinding, len(docs))
	// Set before the library loads, which swap in their own: a lib load
	// restores what it found, and what it finds must be the program's.
	// Insert stdlib scope between base and Root so user declarations shadow stdlib.
	stdlibScope := NewScope(symtab.Root.Parent) // parent = baseScope
	c.scope = stdlibScope
	c.builtinPkg, c.stdlibPkg = c.loadStdlib()
	// A library package the cache already held registered nothing here, so the
	// references its marks bound are taken from the cache instead.
	for kind, sym := range c.libs.roles {
		c.bindBuiltinRole(kind, sym)
	}
	c.stdlibScope = stdlibScope
	symtab.Root.Parent = stdlibScope
	c.scope = symtab.Root

	// One import scope per file, spliced between the package scope and the
	// stdlib. Declarations keep going into Root, so nothing about how a
	// declaration is registered changes; what changes is which imports Root's
	// parent chain reaches, and enterFile is what swaps that. A document with
	// no scope here -- a library's, loaded through this same checker -- binds
	// its imports where importScope says a library's belong.
	for _, d := range docs {
		fs := NewScope(stdlibScope)
		c.fileScopes[d] = fs
		if name := docFileName(d); name != "" {
			c.fileScopesByName[name] = fs
		}
	}

	// Inject all registered platform and language names as namespaces so a
	// target's own declarations are reachable unqualified by name (html.div).
	// The namespace is ambient for every platform. The standard library may
	// also declare a namespace of the same name (lib/std/html.sngl declares
	// `html` for the html.frontend/html.backend placement directives); the
	// target's package goes behind that one rather than shadowing it.
	// A target's package is reached by importing it, like any other. It used
	// to be bound here for every registered target, so `html.div` resolved in
	// a file that imported nothing -- and a misspelled tag reached the element
	// wildcard of a package the program never named. The package's own source
	// binds the namespace while it loads (loadStdlibPackage); an override's
	// target index binds it for the merge (mergeTargetExtensions).
	_ = stdlibScope

	// Check the build target's overrides of the library components they
	// target, as part of loading the target's package, so that user
	// pass1/pass2 see body-bearing library components.
	//
	// Building for a target is an `import _ "sngl:platform/<it>"` nobody
	// wrote, so only the target's package loads here. A program that imports
	// one itself gets the same treatment where the import is checked, which is
	// how it asks to be held to a platform's rules without naming any of its
	// declarations.
	c.targets = c.resolvedTargets()
	for _, pkgName := range c.targetPackages() {
		c.mergeTargetExtensions(pkgName)
	}

	return c
}

// docFileName is the file a document was parsed from, taken from the first
// statement that carries a position. A synthesized document has none, and
// nothing in pass2 needs to find its way back to one.
func docFileName(d *ast.Document) string {
	for _, stmt := range d.Stmts {
		if p := stmt.StmtPos(); p != nil && p.File != "" {
			return p.File
		}
	}
	return ""
}

// saveFile captures which file is current and returns the restore. A library
// package now runs the same pass1 a program's does, and pass1 enters a file
// per document -- so a lib load that happened while the program was mid-file
// left the program with no file current, and the imports registered after it
// bound into the package scope where every sibling could see them.
func (c *checker) saveFile() func() {
	doc, scope := c.doc, c.curFileScope
	return func() {
		c.doc, c.curFileScope = doc, scope
		if c.curFileScope != nil {
			c.symtab.Root.Parent = c.curFileScope
		}
	}
}

// enterFile makes d the current file: its imports come into scope, and
// `c.doc` is what the per-file registration loops read.
func (c *checker) enterFile(d *ast.Document) {
	c.doc = d
	c.curFileScope = c.fileScopes[d]
	if c.curFileScope != nil {
		c.symtab.Root.Parent = c.curFileScope
	}
	// Allocated rather than left nil so that every later pass over this file
	// adds to the same map: claimTopLevel allocates lazily, and a lazily
	// allocated one would be dropped when the next pass resumed the file.
	c.topLevel = map[string]topLevelBinding{}
	c.fileTopLevel[d] = c.topLevel
}

// resumeFile re-enters a file that enterFile has already run over, restoring
// the names it bound. pass1 makes several passes over the package and each one
// has to see what the ones before it claimed in this file -- a declaration
// clashing with an alias is reported where the declaration is registered,
// which is a later pass than the import.
func (c *checker) resumeFile(d *ast.Document) {
	c.doc = d
	c.curFileScope = c.fileScopes[d]
	if c.curFileScope != nil {
		c.symtab.Root.Parent = c.curFileScope
	}
	c.topLevel = c.fileTopLevel[d]
}

// enterFileOf makes the file that pos came from current, so that a body
// checked in pass2 -- which is driven by the package's declarations, not by
// its files -- resolves through the imports of the file it was written in.
// A position naming no file leaves the scope alone: synthesized IR has no
// imports of its own to reach.
func (c *checker) enterFileOf(pos ast.Pos) {
	if pos.File == "" {
		return
	}
	if fs, ok := c.fileScopesByName[pos.File]; ok {
		c.curFileScope = fs
		c.symtab.Root.Parent = fs
	}
}

// symType is a symbol's type, with an inferred return type resolved first.
// Every place the checker turns a resolved symbol into a type goes through
// here, because until a `func f() => expr` has had its body checked its return
// type is nil, and nil reads as void.
func (c *checker) symType(sym ir.Symbol) *ir.Type {
	if fn, ok := sym.(*ir.Func); ok {
		c.ensureReturnType(fn)
	}
	if sym == nil {
		return nil
	}
	// A build-target node read as a value is the target's identity, which is
	// what `host` is compared against.
	if t := c.targetValueType(sym); t != nil {
		return t
	}
	// A read-only variable is read as its value; refuseReadonlyWrite asks the
	// symbol itself whether a write may land in it.
	if t := sym.SymType(); t.IsReadonly() {
		return t.Elems[0]
	}
	return sym.SymType()
}

// ensureReturnType checks fn's body when its return type is still waiting on
// it. pass2 checks bodies in declaration order, so a call written above the
// declaration -- or in whichever file of the package the directory happened to
// be read first -- saw a function with no return type yet and typed the call
// void. Order is not supposed to matter, and across files there is no order to
// appeal to.
//
// Only an expression body infers: a block-bodied function with no annotation
// returns nothing, by declaration rather than by inference.
func (c *checker) ensureReturnType(fn *ir.Func) {
	if fn == nil || fn.Return != nil {
		return
	}
	if fn.AST == nil || fn.AST.Body == nil {
		return
	}
	if c.inferring[fn] {
		// `func f() => f()` has no type to arrive at. Typed invalid rather
		// than left to recur, so the rest of the file checks.
		if c.uninferable == nil {
			c.uninferable = map[*ir.Func]bool{}
		}
		c.uninferable[fn] = true
		fn.Return = TypInvalid
		return
	}
	if c.inferring == nil {
		c.inferring = map[*ir.Func]bool{}
	}
	c.inferring[fn] = true
	defer delete(c.inferring, fn)

	// A top-level body resolves in package scope, not in whatever body was
	// being checked when the call to it was reached.
	savedScope, savedComp := c.scope, c.currentComponent
	c.scope, c.currentComponent = c.symtab.Root, nil
	defer func() { c.scope, c.currentComponent = savedScope, savedComp }()

	// Only the return type is wanted here. pass2 checks this body again in its
	// own order — that pass is the authoritative one, and it is where the
	// diagnostics belong, so anything said here is dropped rather than said
	// twice.
	mark, deferred := len(c.diags), len(c.treeChecks)
	c.checkFuncBody(fn)
	c.diags = c.diags[:mark]
	// A membership check is one of the things a body says, so it is dropped
	// with the rest. No func body reachable here holds a visual node today, so
	// this drops nothing; it is here so that the rollback stays total if one
	// ever does.
	c.treeChecks = c.treeChecks[:deferred]
}

// fileOf brings the imports of the file pos names into scope and returns the
// undo. pass2 is driven by the package's declarations rather than by its
// files, so each body says which file it was written in:
//
//	defer c.fileOf(compDeclPos(comp))()
//
// A position naming no file changes nothing, which is what synthesized IR and
// every single-file package want.
func (c *checker) fileOf(pos ast.Pos) func() {
	savedScope := c.curFileScope
	savedParent := c.symtab.Root.Parent
	c.enterFileOf(pos)
	return func() {
		c.curFileScope = savedScope
		c.symtab.Root.Parent = savedParent
	}
}

// declare binds sym in the current scope, reporting a name already bound there
// instead of letting the later binding silently win. A reserved name is
// reported and then bound anyway, so one error does not become a
// name-not-found at every use.
func (c *checker) declare(pos ast.Pos, sym ir.Symbol) {
	c.rejectReservedName(pos, sym.SymName())
	if err := c.scope.Declare(sym); err != nil {
		c.error(pos, "%s is already declared in this scope", sym.SymName())
	}
}

// varPos is the source position of a var's declaration, or the zero position
// for a synthesized var that has no AST.
func varPos(v *ir.Var) ast.Pos {
	if v.AST != nil {
		if p := v.AST.StmtPos(); p != nil {
			return *p
		}
	}
	return ast.Pos{}
}

// funcDeclPos and compDeclPos are the source positions of a func or component
// declaration, or the zero position for one the checker synthesized.
func funcDeclPos(fn *ir.Func) ast.Pos {
	if fn != nil && fn.AST != nil {
		return fn.AST.Pos
	}
	return ast.Pos{}
}

// overrideFile is the override whose body comp, the copy
// checkPendingExtensions checks it on, holds. A program's override may be written in a
// file other than the declaration's, and it is the override's file whose
// imports its body was written against.
type overrideFile struct {
	comp *ir.Component
	pos  ast.Pos
}

// bodyFilePos is the position of the file comp's body is being read from: the
// override's, while one is installed, and the declaration's otherwise.
func (c *checker) bodyFilePos(comp *ir.Component) ast.Pos {
	if c.overrideFile.comp == comp && comp != nil {
		return c.overrideFile.pos
	}
	return compDeclPos(comp)
}

func compDeclPos(comp *ir.Component) ast.Pos {
	if comp != nil && comp.AST != nil {
		return comp.AST.Pos
	}
	return ast.Pos{}
}

func (c *checker) claimVar(pos ast.Pos, name string) bool {
	if c.scope == c.symtab.Root {
		return c.claimTopLevel(name, pos, bindDecl, "")
	}
	c.rejectReservedName(pos, name)
	prev, dup := c.scope.LookupLocal(name)
	if dup {
		c.error(pos, "%q redeclared in this scope (previous declaration at %s)", name, declPos(prev))
	}
	return !dup
}

// bindVar binds a var or const from a registration path that serves both file
// scope and a component or window body. At file scope the one-name rule
// applies, so shadowing a lifted name stays legal; inside a body any name
// already bound in the same scope is a duplicate.
func (c *checker) bindVar(pos ast.Pos, v *ir.Var) {
	if c.scope == c.symtab.Root {
		c.bindDeclared(c.claimTopLevel(v.Name, pos, bindDecl, ""), v)
		return
	}
	c.declare(pos, v)
}

func (c *checker) error(pos ast.Pos, format string, args ...any) {
	c.diags = append(c.diags, ir.Diagnostic{
		Pos:      pos,
		Msg:      fmt.Sprintf(format, args...),
		Severity: ir.Error,
	})
}

func (c *checker) warn(pos ast.Pos, format string, args ...any) {
	c.diags = append(c.diags, ir.Diagnostic{
		Pos:      pos,
		Msg:      fmt.Sprintf(format, args...),
		Severity: ir.Warning,
	})
}

func (c *checker) pushScope() {
	c.scope = NewScope(c.scope)
}

func (c *checker) popScope() {
	c.scope = c.scope.Parent
}

// topLevelKind distinguishes how a file-scope name was bound. Only a
// declaration written in the file may shadow an imported name; every other
// pairing is ambiguous.
type topLevelKind int

const (
	bindDecl  topLevelKind = iota // declared in this file
	bindAlias                     // an import's namespace alias
	bindDot                       // lifted by a dot import
)

func (k topLevelKind) String() string {
	switch k {
	case bindAlias:
		return "an import alias"
	case bindDot:
		return "a dot import"
	default:
		return "a declaration"
	}
}

type topLevelBinding struct {
	kind topLevelKind
	path string // import path, for the two import kinds
	pos  ast.Pos
}

// claimTopLevel records name as bound and reports a conflict with an existing
// binding. Returns false when the caller should skip binding.
//
// The scope a claim is held to is the scope the binding has: an import binds
// into one file, a declaration into the whole package. So two claims are
// compared in `topLevel` (per file) or in `pkgDecls` (per package) accordingly.
//
// A declaration written in the file wins over a dot-imported name — that is the
// documented override story, and it is unambiguous because only one of the two
// is written here. Everything else (two declarations, two aliases, two dot
// imports of one name, an alias against a declaration) has no tiebreak, so it
// is an error rather than a silent last-wins.
// markForeign records every declaration an import contributes, so member
// access can tell a type declared here from one that merely arrived here.
func (c *checker) markForeign(pkg *ir.Package) {
	if pkg == nil {
		return
	}
	if c.foreign == nil {
		c.foreign = map[ir.Symbol]bool{}
	}
	// The package's own root only. EachSymbol would walk the parent chain,
	// and an imported package's root parents whatever scope was current when
	// it loaded — for an import inside a platform block, the importing file's
	// own scope, whose declarations are not foreign to it.
	if pkg.Symbols.Root == nil {
		return
	}
	for _, sym := range pkg.Symbols.Root.Symbols {
		if _, isComp := sym.(*ir.Component); isComp || ir.IsTypeDecl(sym) {
			c.foreign[sym] = true
		}
	}
}

// rejectForeignUnexported reports an unexported member read through a
// declaration that belongs to another package. Unexported names are private to
// their declaring package; without this they were reachable from anywhere the
// type itself was, since only the type name is gated on import.
func (c *checker) rejectForeignUnexported(pos ast.Pos, owner ir.Symbol, ownerName, member string) bool {
	if !c.foreign[owner] || isExportedMemberName(member) {
		return false
	}
	c.error(pos, "%s.%s is unexported and cannot be used outside its package", ownerName, member)
	return true
}

// structField resolves a field on sd by name, enforcing that an unexported
// field stays private to the package declaring sd. Every by-name field lookup
// goes through here rather than ranging over sd.Fields, so a new access path
// cannot reach a private field by forgetting a check.
func (c *checker) structField(pos ast.Pos, sd *ir.StructDef, name string) *ir.StructField {
	if sd == nil || c.rejectForeignUnexported(pos, sd, sd.Name, name) {
		return nil
	}
	if f := findField(sd, name); f != nil {
		return f
	}
	if c.nativeValues {
		return findNativeField(sd, name)
	}
	return nil
}

// enumMember reports whether ed declares name, under the same visibility rule
// as structField.
func (c *checker) enumMember(pos ast.Pos, ed *ir.EnumDef, name string) bool {
	if ed == nil || c.rejectForeignUnexported(pos, ed, ed.Name, name) {
		return false
	}
	for _, m := range ed.Members {
		if m.Name == name {
			return true
		}
	}
	return false
}

// suggestAlias proposes a short alias for a package whose default name is
// taken, so the diagnostic can show a working import line.
func suggestAlias(name string) string {
	for n := 2; n <= len(name); n++ {
		if candidate := name[:n]; candidate != name {
			return candidate
		}
	}
	return name + "pkg"
}

func isExportedMemberName(name string) bool {
	return name != "" && name[0] != '_'
}

// claimPackage reports a second declaration of name in this package, whichever
// file that one is in, and returns false when the caller should bind nothing.
// It only reads pkgDecls; the name is reserved by claimTopLevel once the
// file-scope claim has also succeeded, so a declaration that binds nothing
// reserves nothing.
func (c *checker) claimPackage(name string, pos ast.Pos) bool {
	prev, dup := c.pkgDecls[name]
	if !dup {
		return true
	}
	where := "package"
	if prev.File == pos.File {
		where = "file"
	}
	c.error(pos, "%q redeclared in this %s (previous declaration at %s)", name, where, prev)
	return false
}

func (c *checker) claimTopLevel(name string, pos ast.Pos, kind topLevelKind, path string) bool {
	if name == "" || name == "_" {
		return true
	}
	if c.rejectReservedName(pos, name) {
		return false
	}
	// Package before file, so two declarations in one file keep the
	// redeclaration wording rather than the file-scope conflict's.
	if kind == bindDecl && !c.claimPackage(name, pos) {
		return false
	}
	if !c.claimFile(name, pos, kind, path) {
		return false
	}
	if kind == bindDecl {
		if c.pkgDecls == nil {
			c.pkgDecls = map[string]ast.Pos{}
		}
		c.pkgDecls[name] = pos
	}
	return true
}

// claimFile records name as bound at file scope and reports a conflict with an
// existing binding there.
func (c *checker) claimFile(name string, pos ast.Pos, kind topLevelKind, path string) bool {
	if c.topLevel == nil {
		c.topLevel = map[string]topLevelBinding{}
	}
	prev, exists := c.topLevel[name]
	if !exists {
		c.topLevel[name] = topLevelBinding{kind: kind, path: path, pos: pos}
		return true
	}
	// A declaration shadows a dot-imported name — that is the documented
	// override story, and it is unambiguous because only one of the two is
	// written here. It does not shadow an alias: the alias names a package,
	// and silently rebinding it would break every qualified reference to it.
	if kind == bindDecl && prev.kind == bindDot {
		c.topLevel[name] = topLevelBinding{kind: kind, pos: pos}
		return true
	}
	// Re-binding the same name from the same import is not a conflict.
	if kind == prev.kind && kind != bindDecl && path == prev.path {
		return true
	}
	switch {
	case kind == bindDot && prev.kind == bindDot:
		c.error(pos, "dot import of %q lifts %q, already lifted by dot import of %q; qualify one of them with an alias",
			path, name, prev.path)
	case kind == bindAlias:
		// An import whose alias is already taken. The alias is the caller's to
		// choose, so naming the way out is more useful than naming the clash.
		c.error(pos, "%q is already bound at file scope by %s (at %s); import it under a different alias, e.g. import %s %q",
			name, prev.kind, prev.pos, suggestAlias(name), path)
	default:
		c.error(pos, "%q is already bound at file scope by %s (at %s)", name, prev.kind, prev.pos)
	}
	return false
}

// firstDoc is the document `doc` starts on: the file whose imports are in
// scope before any pass has entered one. A checker built for no documents at
// all (a native value, a library load) has none.
func firstDoc(docs []*ast.Document) *ast.Document {
	if len(docs) == 0 {
		return nil
	}
	return docs[0]
}

// stmts is every top-level statement of the package, in file order. A package
// is one declaration set, so the file a declaration sits in does not affect
// what it can name.
func (c *checker) stmts() []ast.Stmt {
	if len(c.docs) == 1 {
		return c.docs[0].Stmts
	}
	var out []ast.Stmt
	for _, d := range c.docs {
		out = append(out, d.Stmts...)
	}
	return out
}

// enterPackage switches the checker to docs and returns the restore.
//
// A lib package loads lazily -- the first import that names it, or the error
// path that searches every package for a "did you forget an import?" hint --
// so the load fires in the middle of the program's own pass1. It then runs
// that same pass1, which opens by clearing the per-package registration state
// below. Restoring only c.docs left the rest cleared for the remainder of the
// program's pass1:
//
//   - topLevel is the file-scope claim table, so every name claimed before the
//     load was forgotten and a later declaration colliding with one went
//     unreported. A component whose prop names an unknown type is enough to
//     trigger it, because the hint search loads every public package.
//   - replaces is the import-replace map, collected once at the top of pass1
//     for the whole package. Cleared mid-import-loop, a later
//     `import "p" => "url"` resolves without its replacement.
//   - pendingPkgBody accumulates the program's top-level visual nodes across
//     pass1 rather than being reset by it, so the loaded package would append
//     its own to the program's.
//
// The rule is that anything pass1 touches is this package's, whether it resets
// it or builds it up. TestEnterPackageRestoresWhatPass1Resets enforces exactly
// that, and is what caught pendingPkgBody: the field and the guard arrived on
// separate branches, so neither failed until they met on main.
//
// Anything pass1 resets belongs here. The two are one function because the
// bug is precisely that they were not.
func (c *checker) enterPackage(docs []*ast.Document) func() {
	savedDocs, savedTopLevel := c.docs, c.topLevel
	savedReplaces, savedPending := c.replaces, c.pendingPkgBody
	savedPkgDecls, savedInits := c.pkgDecls, c.pendingInits
	// The queue pass1 holds its marks in. A lib package's own pass1 arms a
	// fresh one, so the program's -- still filling, since the load happened
	// from inside it -- has to come back.
	savedMarks := c.pendingMarks
	// A package loads lazily, so the load may interrupt a body of the
	// program's: an import resolved from inside a function body leaves
	// funcDepth set, and the loaded package's own component bodies are then
	// checked as though they were written in that function. `run` in
	// markup's `bold` was refused as a visual node in a function body, and
	// which fixture hit it depended on where the first import of the package
	// happened to sit.
	savedFuncDepth, savedLoopDepth := c.funcDepth, c.loopDepth
	savedComp := c.currentComponent
	c.funcDepth, c.loopDepth, c.currentComponent = 0, 0, nil
	// The same holds for the expression the load interrupted. An undefined
	// name's hint loads every public package from inside the expression it was
	// read in, and `r=nope` on a float prop left `float` expected: the loaded
	// package's `f.trim().length() > 0` then checked its `0` as a float and
	// reported a library error in place of the program's.
	savedExpected, savedReturn, savedNothing := c.expected, c.returnType, c.returnsNothing
	savedStmtCall := c.stmtCall
	savedFunc, savedOuter, savedNested := c.currentFunc, c.funcOuterScope, c.nestedScope
	c.expected, c.returnType, c.stmtCall = nil, nil, nil
	c.returnsNothing = false
	c.currentFunc, c.funcOuterScope, c.nestedScope = nil, nil, nil
	restoreNarrow := c.clearNarrowings()
	restoreFile := c.saveFile()
	c.docs = docs
	// A library package is its own declaration set: a name the program already
	// declared must not read as a redeclaration inside lib/, or the reverse.
	c.pkgDecls = nil
	// Cleared rather than merely saved: pass1 accumulates into this one, so
	// left in place the loaded package would append its own top-level body to
	// the program's. No lib package writes one today, which is the only reason
	// that is a latent leak rather than a live one.
	c.pendingPkgBody = nil
	c.pendingInits = nil
	return func() {
		restoreFile()
		c.docs, c.topLevel = savedDocs, savedTopLevel
		c.replaces, c.pendingPkgBody = savedReplaces, savedPending
		c.pkgDecls, c.pendingInits = savedPkgDecls, savedInits
		c.pendingMarks = savedMarks
		c.funcDepth, c.loopDepth = savedFuncDepth, savedLoopDepth
		c.currentComponent = savedComp
		c.expected, c.returnType, c.returnsNothing = savedExpected, savedReturn, savedNothing
		c.stmtCall = savedStmtCall
		c.currentFunc, c.funcOuterScope, c.nestedScope = savedFunc, savedOuter, savedNested
		restoreNarrow()
	}
}

// pass1 registers every declaration in the package. Each stage runs across all
// files before the next begins, which is what makes a forward reference work
// between two files as it already did within one: every type name exists
// before any struct body is resolved, and every type and component exists
// before any const, var or func signature names one.
//
// `topLevel` is reset per file rather than per package: an alias is one file's
// business. Two files declaring one name is `pkgDecls`, which is not.
func (c *checker) pass1() {
	// Collect replace map for the whole package before any import is
	// resolved, so declaration order of `import "p" => "url"` relative to bare
	// `import "p"` does not matter -- across files as well as within one.
	// Outer (cfg.Replaces) wins over this package's own.
	c.replaces = map[string]string{}
	for _, stmt := range c.stmts() {
		imp, ok := stmt.(*ast.Import)
		if !ok || imp.Replace == "" {
			continue
		}
		if _, dup := c.replaces[imp.Path]; dup {
			c.error(imp.Pos, "duplicate import replace for %q", imp.Path)
			continue
		}
		c.replaces[imp.Path] = imp.Replace
	}
	maps.Copy(c.replaces, c.cfg.Replaces)

	// Imports must be processed first so their namespaces are in scope before
	// any resolveType call inside a component, struct, or func declaration.
	for _, d := range c.docs {
		c.enterFile(d)
		for _, stmt := range d.Stmts {
			if imp, ok := stmt.(*ast.Import); ok {
				c.registerImport(imp)
			}
		}
		c.fileTopLevel[d] = c.topLevel
	}
	// The imports whose scheme a plugin serves, now that every import that
	// could bring one has.
	c.resolveDeferredImports()

	// Pre-register type declarations so they're visible for forward references
	// (test functions referencing later types, a struct field or component prop
	// naming a type declared later, mutually recursive structs). Register every
	// type NAME first — structs as field-less shells — then resolve struct
	// fields in a sub-pass once all shells exist. Components are registered
	// after the shells because their prop/children types may name any of them.
	type pendingShell struct {
		doc *ast.Document
		sd  *ir.StructDef
	}
	type pendingComp struct {
		doc  *ast.Document
		decl *ast.ComponentDecl
	}
	type pendingEnum struct {
		doc *ast.Document
		ed  *ir.EnumDef
	}
	type pendingAlias struct {
		doc *ast.Document
		a   *ir.Alias
	}
	var structShells []pendingShell
	var enumShells []pendingEnum
	var aliases []pendingAlias
	var pendingComponents []pendingComp
	c.pendingMarks = &[]pendingMark{}
	c.pendingInits = &[]pendingInit{}
	for _, d := range c.docs {
		c.resumeFile(d)
		for _, stmt := range d.Stmts {
			switch s := stmt.(type) {
			case *ast.StructDef, *ast.EnumDef, *ast.UnitDef:
				if a, ok := c.registerAliasDecl(s); ok {
					aliases = append(aliases, pendingAlias{d, a})
					continue
				}
			}
			switch s := stmt.(type) {
			case *ast.StructDef:
				structShells = append(structShells, pendingShell{d, c.registerStructShell(s)})
			case *ast.EnumDef:
				enumShells = append(enumShells, pendingEnum{d, c.registerEnum(s)})
			case *ast.UnitDef:
				c.registerUnit(s)
			case *ast.ComponentDecl:
				pendingComponents = append(pendingComponents, pendingComp{d, s})
			}
		}
	}
	membersMark := len(c.familyMembers)
	for _, i := range familiesFirst(pendingComponents, func(p pendingComp) *ast.ComponentDecl { return p.decl }) {
		p := pendingComponents[i]
		c.resumeFile(p.doc)
		c.registerComponent(p.decl)
	}
	c.checkFamilyMembersFrom(membersMark)
	for _, p := range structShells {
		c.resumeFile(p.doc)
		c.resolveStructBody(p.sd)
	}
	for _, p := range aliases {
		c.resumeFile(p.doc)
		c.resolveAlias(p.a)
	}
	for _, p := range enumShells {
		c.resumeFile(p.doc)
		c.resolveEnumBody(p.ed)
	}
	for _, p := range structShells {
		c.resumeFile(p.doc)
		c.reportZeroIsItself(p.sd)
	}
	for _, p := range enumShells {
		c.resumeFile(p.doc)
		c.reportZeroIsItself(p.ed)
	}

	for _, d := range c.docs {
		c.resumeFile(d)
		for _, stmt := range d.Stmts {
			switch s := stmt.(type) {
			case *ast.Import, *ast.EnumDef, *ast.StructDef, *ast.UnitDef, *ast.ComponentDecl:
				continue // already registered above
			case *ast.ContextDecl:
				c.registerRootContextDecl(s)
			case *ast.ConstDecl:
				c.registerConstShells(s)
			case *ast.VarDecl:
				c.registerVars(s)
			case *ast.FuncDef:
				c.registerFunc(s)
			case *ast.VisualNode:
				c.registerRootVisualNode(s)
			case *ast.CallStmt:
				// Everything here is the package's body: `counter()` -- a
				// component instantiated with no block -- parses as a call, and is
				// the composition a top-level body is usually made of.
				if vn := c.directiveCallStmt(s); vn != nil {
					c.registerRootVisualNode(vn)
				} else {
					c.pendingPkgBody = append(c.pendingPkgBody, s)
				}
			case *ast.IfStmt, *ast.ForStmt, *ast.MatchStmt:
				// Part of the package body: an `if` or a `for` is not a node,
				// it is how the nodes under it got there, and the root tree is
				// what makes that the shape a program's root nodes are written
				// in -- `if host == html.platform { … }`. Held for
				// pass2 with the rest of the body, which is where a node
				// inside one is built. Dropped here, a root-level branch
				// reached nothing at all and the program rendered none of it.
				c.pendingPkgBody = append(c.pendingPkgBody, stmt)
			case *ast.DisabledDecl:
			case *ast.Comment:
			default:
				// An assignment, a return or a loop's break: what a handler
				// or a function runs, and nothing runs the top of a file.
				// Dropped here, `n = 1` checked clean and did nothing.
				if p := stmt.StmtPos(); p != nil {
					c.error(*p, "a statement cannot be written at the top of a file: it runs in a handler or a function")
				}
			}
		}
	}

	// Check deferred top-level const values now that every const shell, type,
	// and func is registered (enables forward references between consts and
	// bare enum members in const initializers).
	// Every declaration is registered, so every macro a mark may name is in
	// scope, and every shell is filled: what a mark says about a struct can
	// be judged by its fields. The initializers below read what the marks
	// said.
	c.runPendingMarks()
	c.bindProtocols()

	c.checkPendingConstInits()
	c.checkPendingInits()
}

func (c *checker) registerImport(imp *ast.Import) {
	// Resolve the effective target URL: the import's own Replace wins, else
	// look the local path up in the replace map, else use the path as-is.
	target := imp.Path
	if imp.Replace != "" {
		target = imp.Replace
	} else if mapped, ok := c.replaces[imp.Path]; ok {
		target = mapped
	}

	scheme, uri := ParseScheme(target)
	// An import no built-in importer serves waits until the package's other
	// imports have brought the schemes plugins declare (schemes.go).
	if c.deferImport(imp, scheme) {
		return
	}
	// A dot import keeps "." here rather than deriving a namespace name it
	// never binds: consumers match ir.Import.Alias against a namespace they
	// are resolving, and a derived name would make those matches succeed.
	alias := imp.Alias
	if alias == "" {
		alias = NamespaceFromPath(imp.Path)
	}

	irImport := &ir.Import{
		AST:     imp,
		Path:    imp.Path,
		Alias:   alias,
		Replace: imp.Replace,
	}

	// sngl:platform/<n> and sngl:language/<n> load through libPkg like
	// any other embedded package. The registered plugin is still consulted for
	// the one thing the lib tree cannot say: whether the target exists at all
	// here.
	platName, isPlatform := "", false
	langName, isLanguage := "", false
	if scheme == "sngl" {
		platName, isPlatform = strings.CutPrefix(uri, "platform/")
		langName, isLanguage = strings.CutPrefix(uri, "language/")
	}

	if isPlatform {
		// A package below a platform's own -- sngl:platform/win32/api, its
		// generated declarations -- is that platform's, and there where it
		// is.
		platName, _, _ = strings.Cut(platName, "/")
		var target ir.Platform
		for _, p := range c.cfg.Platforms {
			if p.PlatformIdentifier() == platName {
				target = p
				break
			}
		}
		if target == nil {
			c.error(imp.Pos, "unknown platform %q", platName)
		} else if err := targetUnavailable(target); err != nil {
			c.error(imp.Pos, "platform %q is unavailable here: %v", platName, err)
		} else {
			// A platform need not ship declarations (`none` does not); the
			// namespace is still bound.
			if c.hasLibPkg(uri) {
				irImport.Pkg = c.libPkg(uri)
			}
		}
	} else if isLanguage {
		var target ir.Language
		for _, l := range c.cfg.Languages {
			if l.LanguageIdentifier() == langName {
				target = l
				break
			}
		}
		if target == nil {
			c.error(imp.Pos, "unknown language %q", langName)
		} else {
			if c.hasLibPkg(uri) {
				irImport.Pkg = c.libPkg(uri)
			}
		}
	} else if scheme == "sngl" {
		// The standard library. A scheme keeps it from colliding with a local
		// package directory of any name — the collision a reserved bare path
		// like "std" would reintroduce.
		// sngl:internal/<name> is the compiler's own tier, importable only
		// from library source.
		internal := strings.HasPrefix(uri, "internal/")
		if internal && !c.inLibSource() && !c.cfg.byLibrary && c.cfg.libraryScheme == "" {
			c.error(imp.Pos, "%q is internal to the compiler and cannot be imported", target)
			return
		}
		// Every library package is a directory under lib/, macro-only ones
		// included: a package declares its macros the way it declares
		// anything else, so the layout is the whole answer to whether one
		// exists. hasLibPkg rather than HasPackage: Config.LibSources
		// substitutes the source of an embedded package, and a substituted one
		// has to resolve.
		if !c.hasLibPkg(uri) {
			if internal {
				c.error(imp.Pos, "unknown internal package %q", uri)
			} else {
				c.error(imp.Pos, "unknown stdlib package %q (have: %s)", uri, strings.Join(c.importablePackages(), ", "))
			}
			return
		}
		if uri == "builtin" {
			c.error(imp.Pos, "sngl:builtin is always in scope; remove the import")
			return
		}
		irImport.Pkg = c.libPkg(uri)
	} else if c.unresolvedImport {
		// Reported once the package's own schemes are known; bound with no
		// package meanwhile.
		c.uncacheable = true
	} else if plugin := c.pluginScheme(scheme); plugin != nil {
		// A scheme a plugin serves: its handler writes the package.
		c.uncacheable = true
		if docs := c.generateScheme(imp, plugin, uri); len(docs) > 0 {
			irImport.Pkg = c.checkSchemePackage(docs, nil, scheme, uri, true, plugin.Library)
			// What the package declares is reached by the import's name, and
			// the path of this one gives none -- a maven: coordinate, whose
			// last segment is the whole of it. A package declaring nothing
			// to name, a c: import's link, needs none.
			if imp.Alias == "" && !isName(alias) && len(irImport.Pkg.Symbols.Root.Symbols) > 0 {
				c.error(imp.Pos, "import %q needs an alias: its path gives no name", imp.Path)
			}
		}
	} else if scheme != "" && c.cfg.Resolver != nil {
		// Scheme import. Try FS-backed schemes first (git://, http://, …) so
		// remote SNGL packages resolve to .sngl docs; fall back to native
		// scheme importers (go:, ts://, …) for language sources.
		c.uncacheable = true
		docs, subFS, err := c.cfg.Resolver.ResolveSchemeFS(scheme, uri, c.cfg.Dir)
		if err != nil {
			c.error(imp.Pos, "import %q: %v", imp.Path, err)
		} else if len(docs) > 0 {
			irImport.Pkg = c.checkSchemePackage(docs, subFS, scheme, uri, false, false)
		} else {
			native, err := c.cfg.Resolver.ResolveScheme(scheme, uri, c.cfg.Dir)
			if err != nil {
				c.error(imp.Pos, "import %q: %v", imp.Path, err)
			}
			irImport.Native = native
			if native != nil {
				// No Path: PkgPath names a SNGL package, which pruning and
				// ir.Convert qualify by; a native declaration is identified by its
				// Foreign origin.
				nsPkg := &ir.Package{
					Structs:        native.Structs,
					Enums:          native.Enums,
					Funcs:          native.Funcs,
					Vars:           native.Vars,
					Symbols:        NewSymbolTable(),
					LiftedCaptures: map[*ir.Func]map[ir.Symbol]string{},
					AddressedVars:  map[*ir.Var]bool{},
				}
				for _, s := range native.Structs {
					s.Pkg = nsPkg
					c.bindLib(imp.Pos, nsPkg.Symbols.Root, s)
				}
				for _, e := range native.Enums {
					e.Pkg = nsPkg
					if e.Format == nil {
						e.Format = ir.NewDefaultFormat(e.SymType(), nsPkg)
					}
					c.bindLib(imp.Pos, nsPkg.Symbols.Root, e)
				}
				for _, f := range native.Funcs {
					f.Pkg = nsPkg
					c.bindLib(imp.Pos, nsPkg.Symbols.Root, f)
				}
				for _, v := range native.Vars {
					v.Pkg = nsPkg
					c.bindLib(imp.Pos, nsPkg.Symbols.Root, v)
				}
				irImport.Pkg = nsPkg
			}
		}
	} else if c.cfg.generatedBy != "" {
		c.error(imp.Pos, "import %q: %s was generated by a plugin and has no directory, so it may not import by path", imp.Path, c.cfg.generatedBy)
	} else if c.cfg.Resolver != nil {
		// A `./` or `../` import is relative to the file that wrote it, so it
		// is rebased onto the importing package's own path before the resolver
		// sees it. Without that, `../calc` inside an imported `keypad/`
		// resolved against the root and looked for a sibling of the program.
		// A bare path stays as written -- that is what a replace target is,
		// and it names a package rather than a neighbor.
		dirPath := uri
		if strings.HasPrefix(uri, "./") || strings.HasPrefix(uri, "../") {
			dirPath = path.Join(c.cfg.PkgPath, uri)
		}
		// Cycle detection is a stack, not a memory: the same package imported
		// by two files of one package is a package imported twice, and only a
		// package that imports itself back is a cycle.
		switch {
		case c.visited[dirPath]:
			c.error(imp.Pos, "import cycle detected: %q", imp.Path)
			c.importCycle = true
		case c.dirPkgs[dirPath] != nil:
			irImport.Pkg = c.dirPkgs[dirPath]
			if e := c.dirEntries[dirPath]; e != nil {
				c.adoptContexts(e.pkg)
			}
			c.noteDep(c.dirEntries[dirPath])
		default:
			c.visited[dirPath] = true
			docs, err := c.cfg.Resolver.Resolve(c.cfg.FS, dirPath)
			switch {
			case err != nil:
				c.error(imp.Pos, "import %q: %v", imp.Path, err)
			case len(docs) == 0:
				// A directory holding no SNGL is no package: left unreported,
				// every member read through it went unchecked.
				c.error(imp.Pos, "import %q: the directory holds no .sngl files", imp.Path)
			}
			defer delete(c.visited, dirPath)
			key := c.entryKey("dir", dirPath)
			if len(docs) == 0 {
				c.uncacheable = true
			} else if e := c.cachedDir(key, docs); e != nil {
				c.useEntry(e, map[*pkgEntry]bool{})
				irImport.Pkg = e.exported
				c.noteDep(e)
			} else {
				// The package's files together, not one at a time: a
				// declaration in one may be named by an annotation in another,
				// and checking them separately left each without its siblings
				// in scope.
				//
				// PkgPath is what a relative import inside it resolves
				// against, and visited/dirPkgs are shared so a sibling
				// importing the same package is neither a cycle nor a second
				// copy of its types.
				rep := &nestedReport{}
				pkg, diags := CheckPackage(docs, &Config{
					FS:         c.cfg.FS,
					Dir:        c.cfg.Dir,
					PkgPath:    dirPath,
					Resolver:   c.cfg.Resolver,
					visited:    c.visited,
					dirPkgs:    c.dirPkgs,
					dirEntries: c.dirEntries,
					report:     rep,
					inScheme:   c.cfg.inScheme,
					Languages:  c.cfg.Languages,
					Platforms:  c.cfg.Platforms,
					Replaces:   c.replaces,
					Targets:    c.targets,
					LibSources: c.cfg.LibSources,
					libs:       c.libs,
					hold:       c.hold,
					generating: c.generating,
				})
				c.diags = append(c.diags, diags...)
				// A plugin's handler runs in the checked package, and what a
				// stored answer from it depends on is this origin's code.
				pkg.Origin = &ir.PackageOrigin{Dir: dirPath, Docs: docs}
				// mergePkgInto builds the view an importer sees: the package's
				// own declarations, and not the names its own dot imports
				// lifted into its scope. A package does not re-export what it
				// imported, so the checked package's root scope is not that
				// view.
				exported := &ir.Package{Symbols: NewSymbolTable(), LiftedCaptures: map[*ir.Func]map[ir.Symbol]string{}, AddressedVars: map[*ir.Var]bool{}}
				c.mergePkgInto(exported, pkg)
				c.adoptContexts(pkg)
				exported.Origin = pkg.Origin
				irImport.Pkg = exported
				// The view is memoized, not the checked package: two importers
				// of one directory must see one set of declarations, or a
				// value from one cannot be passed to the other.
				c.dirPkgs[dirPath] = exported
				if !c.cfg.inScheme {
					if e := c.keep(key, dirPath, docs, pkg, exported, rep); e != nil {
						c.dirEntries[dirPath] = e
					}
				}
				c.noteDep(c.dirEntries[dirPath])
			}
		}
	}

	owner := c.declPkg()
	owner.Imports = append(owner.Imports, irImport)
	c.adoptAdditions(imp.Pos, irImport.Pkg)

	// A segmented tree reaches this package if any package it imports declares
	// one of its nodes: inlining will bring the nodes here, and the pass that
	// lowers them runs on this package.
	if irImport.Pkg != nil {
		for kind := range irImport.Pkg.FamilyKinds {
			owner.NoteFamilyKind(kind)
		}
	}

	// A dot import flattens the package's symbols into this scope instead of
	// binding a namespace, so its declarations are referenced unqualified.
	if imp.IsDot() {
		c.flattenDotImport(imp, irImport)
		return
	}

	// Declare namespace in scope.
	// If the new namespace is inert (nil pkg) and a namespace with the same
	// alias already exists in scope with a non-nil package (e.g. the
	// predeclared "i18n" stdlib namespace), skip re-declaration so the
	// existing, richer namespace stays accessible. This prevents `import "i18n"`
	// from shadowing the predeclared i18n namespace with a no-op nil-pkg entry.
	ns := &ir.Namespace{
		Name: alias,
		Pkg:  irImport.Pkg,
	}
	if ns.Pkg == nil {
		if existing, ok := c.scope.Lookup(alias); ok {
			if existingNS, ok := existing.(*ir.Namespace); ok && existingNS.Pkg != nil {
				return // keep the existing richer namespace; don't shadow it
			}
		}
	}
	c.markForeign(irImport.Pkg)
	claimed := c.claimTopLevel(alias, imp.Pos, bindAlias, imp.Path)
	c.bindImport(claimed, ns)
}

// checkSchemePackage checks the files a scheme import resolved to as one
// package, however many files it arrived as -- the same rule a directory
// import follows -- and returns the view an importer sees.
func (c *checker) checkSchemePackage(docs []*ast.Document, subFS fs.FS, scheme, uri string, generated, byLibrary bool) *ir.Package {
	key := c.entryKey(fmt.Sprintf("scheme generated=%v byLibrary=%v", generated, byLibrary), scheme+":"+uri)
	if e := c.cachedPkg(key, docs); e != nil {
		c.useEntry(e, map[*pkgEntry]bool{})
		return e.exported
	}
	rep := &nestedReport{}
	cfg := &Config{
		report:     rep,
		inScheme:   true,
		FS:         subFS,
		Dir:        c.cfg.Dir,
		Resolver:   c.cfg.Resolver,
		Languages:  c.cfg.Languages,
		Platforms:  c.cfg.Platforms,
		Replaces:   c.replaces,
		Targets:    c.targets,
		LibSources: c.cfg.LibSources,
		libs:       c.libs,
		hold:       c.hold,
		generating: c.generating,
	}
	if generated {
		cfg.generatedBy = scheme + ":" + uri
		cfg.byLibrary = byLibrary
		cfg.noTargets = byLibrary
		// A generated package has no directory, but what it declares may name
		// a file of the importer's -- the kotlin: scheme's #[kt.source] --
		// which is read where the importer's own would be.
		if subFS == nil {
			cfg.FS, cfg.PkgPath = c.cfg.FS, c.cfg.PkgPath
		}
	}
	pkg, diags := CheckPackage(docs, cfg)
	c.diags = append(c.diags, diags...)
	origin := &ir.PackageOrigin{URI: scheme + ":" + uri, Docs: docs}
	pkg.Origin = origin
	exported := &ir.Package{Symbols: NewSymbolTable(), LiftedCaptures: map[*ir.Func]map[ir.Symbol]string{}, AddressedVars: map[*ir.Var]bool{}}
	c.mergePkgInto(exported, pkg)
	c.adoptContexts(pkg)
	exported.Origin = origin
	c.keep(key, "", docs, pkg, exported, rep)
	return exported
}

// isName reports whether s is an identifier: what a qualified name can
// start with.
func isName(s string) bool {
	for i, r := range s {
		if r != '_' && !unicode.IsLetter(r) && (i == 0 || !unicode.IsDigit(r)) {
			return false
		}
	}
	return s != ""
}

// declPkg is the package a declaration being registered belongs to: the
// library package while one loads, and the program's own otherwise. Every
// registrar appends through this rather than naming c.pkg, which is what lets
// one set of them serve both -- a `sngl:` package and a user package differ in
// where their declarations land, not in how they are built.
//
// Imports go the same way, and for the reason this started as: appending a
// loading library's imports to the program's package would put
// `import std "sngl:ui"` in the IR of every program that reaches i18n.
//
// Contexts too: a context lands on the package that declared it, and that
// package is its Pkg. A context is program-global by design -- the `#locale`
// sngl:i18n declares has to reach the program's own codegen, which reads
// c.pkg.Contexts -- so the program also adopts every context its imports
// reach (adoptLibContexts).
func (c *checker) declPkg() *ir.Package {
	if c.libLoadPkg != nil {
		return c.libLoadPkg
	}
	return c.pkg
}

// adoptAdditions makes what an imported package added to declarations it does
// not own -- methods and overrides -- the importer's too: a method on a type
// is the type's wherever the package that declared it is reached, and an
// override is what the build of the program renders.
func (c *checker) adoptAdditions(pos ast.Pos, src *ir.Package) {
	if src == nil || c.inLibSource() {
		return
	}
	for _, sym := range bySymName(maps.Keys(src.Overlay.Overrides)) {
		ov := src.Overlay.Overrides[sym]
		mine := c.pkg.Overlay.For(sym)
		for _, kind := range []ir.BuiltinKind{ir.BuiltinFamilyPlatform, ir.BuiltinFamilyLanguage} {
			for _, target := range slices.Sorted(maps.Keys(*ov.Of(kind))) {
				body := (*ov.Of(kind))[target]
				dst := mine.Of(kind)
				if *dst == nil {
					*dst = map[string]ir.Override{}
				}
				if held, ok := (*dst)[target]; ok && (held.Pkg != body.Pkg || !slices.Equal(held.Stmts, body.Stmts)) {
					c.error(pos, "%s has two implementations for %q, from two packages this one reaches", sym.SymName(), target)
					continue
				}
				(*dst)[target] = body
			}
		}
	}
	if src.Symbols == nil {
		return
	}
	for _, decl := range bySymName(maps.Keys(src.Symbols.Root.Added)) {
		methods := src.Symbols.Root.Added[decl]
		for _, name := range slices.Sorted(maps.Keys(methods)) {
			if err := ir.AddMethod(c.symtab.Root, decl, methods[name]); err != nil {
				c.error(pos, "method %q on %s is declared by two packages this one reaches", name, decl.SymName())
			}
		}
	}
}

// bySymName is syms in name order, for diagnostics read off a map.
func bySymName(syms iter.Seq[ir.Symbol]) []ir.Symbol {
	return slices.SortedStableFunc(syms, func(a, b ir.Symbol) int { return strings.Compare(a.SymName(), b.SymName()) })
}

// adoptContexts moves an imported package's contexts onto the program's own
// list.
//
// A context is program-global whichever package declared it, which is the rule
// declPkg already states for the library tiers: the loader leaves a `sngl:`
// package's contexts on c.pkg so `#locale` reaches the program's codegen. A
// directory or scheme import is a separate CheckPackage, so its contexts land
// on a list nothing downstream reads -- and a component of that package
// reading one then arrived at lower.computeReachability, which seeds its maps
// from pkg.Contexts, with no entry to write to. That was a panic rather than a
// wrong answer: "assignment to entry in nil map", with no position and no
// mention of the import.
func (c *checker) adoptContexts(src *ir.Package) {
	if src == nil {
		return
	}
	for _, ctx := range src.Contexts {
		if !slices.Contains(c.pkg.Contexts, ctx) {
			c.pkg.Contexts = append(c.pkg.Contexts, ctx)
		}
	}
}

func (c *checker) mergePkgInto(dst, src *ir.Package) {
	if src == nil {
		return
	}
	dst.Structs = append(dst.Structs, src.Structs...)
	dst.Enums = append(dst.Enums, src.Enums...)
	dst.Units = append(dst.Units, src.Units...)
	for kind := range src.FamilyKinds {
		dst.NoteFamilyKind(kind)
	}
	dst.Funcs = append(dst.Funcs, src.Funcs...)
	dst.Components = append(dst.Components, src.Components...)
	dst.Vars = append(dst.Vars, src.Vars...)
	dst.Consts = append(dst.Consts, src.Consts...)
	dst.Imports = append(dst.Imports, src.Imports...)
	dst.Schemes = append(dst.Schemes, src.Schemes...)
	dst.CLinks = append(dst.CLinks, src.CLinks...)
	if src.Symbols != nil {
		dst.Symbols.Root.Added = src.Symbols.Root.Added
	}
	dst.Overlay = src.Overlay
	for _, sd := range src.Structs {
		// Nobody named it, so it is not part of what the package exports.
		if sd.Anon {
			continue
		}
		c.mergeInto(declPos(sd), dst.Symbols.Root, sd)
	}
	for _, ed := range src.Enums {
		c.mergeInto(declPos(ed), dst.Symbols.Root, ed)
	}
	for _, ud := range src.Units {
		c.mergeInto(declPos(ud), dst.Symbols.Root, ud)
	}
	for _, fn := range src.Funcs {
		// A method is reached through its receiver, not by a package-root
		// name, so it never claims one — two types in one package may each
		// declare a `get`.
		if fn.IsMethod() {
			continue
		}
		c.mergeInto(declPos(fn), dst.Symbols.Root, fn)
	}
	for _, comp := range src.Components {
		c.mergeInto(declPos(comp), dst.Symbols.Root, comp)
	}
	for _, v := range src.Vars {
		c.mergeInto(declPos(v), dst.Symbols.Root, v)
	}
	for _, v := range src.Consts {
		c.mergeInto(declPos(v), dst.Symbols.Root, v)
	}
	// A context the package declared, and not one it adopted from its own
	// imports: `p.server(url) { … }` provides it, and `p.server` reads it.
	for _, ctx := range src.Contexts {
		if ctx.Pkg != src || ctx.Name == "" {
			continue
		}
		var pos ast.Pos
		if ctx.AST != nil {
			pos = ctx.AST.Pos
		}
		c.mergeInto(pos, dst.Symbols.Root, ctx)
	}
}

// registerEnum registers an enum's name and members; what a member carries
// is resolved by resolveEnumBody once every type's shell exists.
func (c *checker) registerEnum(e *ast.EnumDef) *ir.EnumDef {
	claimed := c.claimTopLevel(e.Name, e.Pos, bindDecl, "")
	ed := c.buildEnumDef(e)
	c.applyMarks(e, ed)
	c.declPkg().Enums = append(c.declPkg().Enums, ed)
	c.bindDeclared(claimed, ed)
	c.registerNestedMethods(ed.Name, e.TypeParams, e.Funcs())
	return ed
}

// registerStructShell registers a struct's name and type parameters without
// resolving its fields, so the type is visible for forward and mutually
// recursive references. resolveStructBody fills in the fields (and nested
// methods) in a later pass1 sub-pass, once every type shell exists.
func (c *checker) registerStructShell(s *ast.StructDef) *ir.StructDef {
	claimed := c.claimTopLevel(s.Name, s.Pos, bindDecl, "")
	sd := &ir.StructDef{AST: s, Name: s.Name, TypeParams: typeParamShells(s.TypeParams), Pkg: c.declPkg(), Builtin: c.stampBuiltinKind(s.Attrs)}
	// Macro carries no #[builtin] kind: a kind names the IR construct a
	// declaration dispatches to, and this one dispatches to none. It is found
	// by name within the compiler's own package, which no program can import.
	if c.libPkgName == "sngl:"+irPkg && sd.Name == macroTypeName {
		c.macroStruct = sd
	}
	// Recorded as it registers, which the kind stamped above is what makes
	// possible: listOf attaches the library's `list` to every list type, and
	// the package's own signatures resolve before its marks run.
	if c.inLibSource() {
		for _, b := range c.libraryRecords() {
			b.RegisterStruct(sd)
		}
	}
	c.applyMarks(s, sd)
	c.declPkg().Structs = append(c.declPkg().Structs, sd)
	c.bindDeclared(claimed, sd)
	return sd
}

// libraryRecords is where a library load records what it says to the
// phases holding no scope: its own record, which this check reads, and the
// process's, which the phases after a check read.
func (c *checker) libraryRecords() [2]*ir.Builtins {
	return [2]*ir.Builtins{c.libs.builtins, ir.Published()}
}

// listOf is list[elem] as this check's library declares it.
func (c *checker) listOf(elem *ir.Type) *ir.Type { return c.libs.builtins.ListOf(elem) }

// mapOf is map[k, v] as this check's library declares it.
func (c *checker) mapOf(k, v *ir.Type) *ir.Type { return c.libs.builtins.MapOf(k, v) }

func (c *checker) resolveStructBody(sd *ir.StructDef) {
	defer pushTypeParams(c, sd.AST.TypeParams)()
	sd.Fields = c.resolveStructFields(sd.AST)
	// A default is a type reference, so it waits for the same every-shell-exists
	// condition the fields do.
	sd.TypeParams = c.resolveTypeParams(sd.AST.TypeParams)
	c.registerNestedMethods(sd.Name, sd.AST.TypeParams, sd.AST.Funcs())
}

// registerBodyDecl registers one declaration written inside a body: the name
// binds in the scope collectComponentDecls pushed rather than at file scope,
// and nothing else about the declaration differs. Returns the symbol pass2
// rebinds, or nil for a statement that is not one of these four kinds.
//
// owner names the body, which is what passHoistBodyTypes renames after when
// two bodies claim one name; "" for a body the caller cannot name.
func (c *checker) registerBodyDecl(stmt ast.Stmt, owner string) ir.Symbol {
	if p := stmt.StmtPos(); isAliasDecl(stmt) && p != nil {
		c.error(*p, "an alias is declared at a package's top level")
		return nil
	}
	switch s := stmt.(type) {
	case *ast.ComponentDecl:
		// A component's flat-namespace collision is narrower -- only a
		// recursion cycle survives inlining under its declared name -- and is
		// reportBodyComponentCollisions' after pass2.
		//
		// An override written here is reported and registers nothing, and
		// a nil *Component handed back as a Symbol is no nil: the body's
		// next declare of it dereferenced it.
		if comp := c.registerComponentDecl(s, true); comp != nil {
			return comp
		}
		return nil
	case *ast.StructDef:
		sd := c.buildStructDef(s)
		sd.Builtin = c.stampBuiltinKind(s.Attrs)
		sd.BodyOwner = owner
		c.applyMarks(s, sd)
		c.declPkg().Structs = append(c.declPkg().Structs, sd)
		c.declare(s.Pos, sd)
		c.registerNestedMethods(sd.Name, s.TypeParams, s.Funcs())
		return sd
	case *ast.EnumDef:
		ed := c.buildEnumDef(s)
		ed.BodyOwner = owner
		c.applyMarks(s, ed)
		c.declPkg().Enums = append(c.declPkg().Enums, ed)
		c.declare(s.Pos, ed)
		c.resolveEnumBody(ed)
		c.reportZeroIsItself(ed)
		c.registerNestedMethods(ed.Name, s.TypeParams, s.Funcs())
		return ed
	case *ast.UnitDef:
		ud := c.buildUnitDef(s)
		ud.BodyOwner = owner
		c.applyMarks(s, ud)
		c.declPkg().Units = append(c.declPkg().Units, ud)
		c.declare(s.Pos, ud)
		return ud
	}
	return nil
}

func (c *checker) registerUnit(u *ast.UnitDef) {
	claimed := c.claimTopLevel(u.Name, u.Pos, bindDecl, "")
	ud := c.buildUnitDef(u)
	c.applyMarks(u, ud)
	c.declPkg().Units = append(c.declPkg().Units, ud)
	c.bindDeclared(claimed, ud)
}

// refuseBodyOption reports a const of a body marked `#[build.opt]`: the
// command line names an option by the package's name for it. Asked once the
// const's marks have run.
func (c *checker) refuseBodyOption(pos ast.Pos, v *ir.Var) {
	c.afterMarks(func() {
		if v.Option {
			c.error(pos, "build option %q is declared in a body; an option is a const of the package", v.Name)
			v.Option = false
		}
	})
}

func (c *checker) registerConsts(decl *ast.ConstDecl) {
	for _, spec := range decl.Specs {
		typ := c.resolveType(spec.Type)
		var initExpr ir.Expr
		// Validate const initializer only references consts/literals.
		if spec.Default != nil {
			if name := c.nonConstRef(spec.Default); name != "" {
				// Forward-reference: a plain identifier that isn't yet in scope.
				// Sentinel names like "<function call>" come from non-ident
				// non-const refs and stay in the original "non-const" wording.
				if !strings.HasPrefix(name, "<") {
					if _, declared := c.scope.Lookup(name); !declared {
						c.error(decl.Pos, "const initializer forward-references %q (declare it earlier)", name)
					} else {
						c.error(decl.Pos, "const initializer references non-const %q", name)
					}
				} else {
					c.error(decl.Pos, "const initializer references non-const %q", name)
				}
			}
			initExpr = c.checkExprExpecting(spec.Default, annotated(spec.Type, typ))
			initExpr = c.coerce(spec.Default, initExpr, typ, initSlot(decl.Pos))
			typ = c.typeFromInit(typ, initExpr, *spec.Default.ExprPos())
		}
		for _, name := range spec.Names {
			v := &ir.Var{
				AST:     decl,
				Name:    name,
				Type:    typ,
				Init:    initExpr,
				IsConst: true,
			}
			// A mark means the same thing wherever the declaration sits; one
			// written on a const of a body used to do nothing and say nothing.
			c.applyMarks(decl, v)
			c.refuseBodyOption(spec.Pos, v)
			c.declPkg().Consts = append(c.declPkg().Consts, v)
			c.bindVar(decl.Pos, v)
		}
	}
}

// registerConstShells registers a top-level const decl's names (as const Var
// shells with resolved types but no value yet) and defers value checking to
// checkPendingConstInits. This lets a const forward-reference another const or
// use a bare enum member of its declared type — both of which the eager
// registerConsts path rejects because it checks the value before later
// declarations exist.
func (c *checker) registerConstShells(decl *ast.ConstDecl) {
	for _, spec := range decl.Specs {
		// An un-annotated const backed by a literal gets its concrete type on
		// the shell immediately, so a later `var x = SOME_CONST` (registered
		// before the deferred checkPendingConstInits runs) infers the const's
		// type rather than none. Non-literal initializers still resolve in the
		// deferred pass.
		var typ *ir.Type
		switch {
		case spec.Type != nil:
			typ = c.resolveType(spec.Type)
		default:
			typ = literalConstType(spec.Default)
			if typ == nil {
				typ = TypInvalid
			}
		}
		vars := make([]*ir.Var, 0, len(spec.Names))
		for _, name := range spec.Names {
			v := &ir.Var{AST: decl, Name: name, Type: typ, IsConst: true}
			c.applyMarks(decl, v)
			// A const with no initializer names a host value and nothing
			// else: `#[go.native("math", "math.Pi")] const pi float` is the
			// whole of why the initializer is optional. Without one it is a
			// name with no value at all, and every read of it would compile
			// to whatever the target's zero happens to be -- the counterpart
			// of the rule checkFuncBody applies to a bodyless func. A
			// predeclared const is the other answer: the compiler supplies it.
			if spec.Default == nil {
				pos, name := spec.Pos, name
				c.afterMarks(func() {
					if !ir.IsHostValue(v) && !v.Builtin.IsConst() {
						c.error(pos, "const %q has no value: give it one, or name the host value it is with a native mark", name)
					}
				})
			}
			c.declPkg().Consts = append(c.declPkg().Consts, v)
			c.bindVar(decl.Pos, v)
			vars = append(vars, v)
		}
		c.pendingConstInits = append(c.pendingConstInits, pendingConstInit{
			decl: decl, spec: spec, typ: typ, vars: vars,
		})
	}
}

// literalConstType returns the concrete type of a const initializer that is a
// plain literal, or nil when the initializer is absent or non-literal (in
// which case the type is resolved later by checkPendingConstInits).
func literalConstType(e ast.Expr) *ir.Type {
	lit, ok := e.(*ast.LiteralExpr)
	if !ok {
		return nil
	}
	switch lit.Kind {
	case ast.LiteralInt:
		return TypInt
	case ast.LiteralFloat:
		return TypFloat
	case ast.LiteralStringQuoted, ast.LiteralStringBackticked, ast.LiteralStringTrippleQuoted:
		return TypString
	case ast.LiteralBool:
		return TypBool
	}
	return nil
}

// checkPendingConstInits checks the value of every deferred top-level const now
// that all const shells, types, and funcs are registered. Const-ness is judged
// on the resolved IR via ir.IsConst (so a bare enum member or a forward const
// reference is accepted); nonConstRef is consulted only to phrase the error
// when the value is genuinely non-const.
func (c *checker) checkPendingConstInits() {
	for _, p := range c.pendingConstInits {
		if p.spec.Default == nil {
			if len(p.vars) > 0 && p.vars[0].Option {
				c.error(p.spec.Pos, "build option %q has no default: write the value a build takes when the command line gives none", p.vars[0].Name)
			}
			continue
		}
		// A mark that supplied both the type and the value has already said
		// what this const is -- a target identity is a string in the source
		// and a target type in the IR, which is the one thing this pass cannot
		// reconcile for it. `null` is the other: written `= 0`, so the shell
		// took int, and checked here it would put int back over the type its
		// mark gave it, which nothing sets again.
		if len(p.vars) > 0 && (p.vars[0].Synthesized || p.vars[0].Builtin.IsConst()) && p.vars[0].Init != nil {
			continue
		}
		// Deferred out of the per-file loop, so each initializer says which
		// file it was written in rather than inheriting the last one's
		// imports.
		restore := c.fileOf(p.decl.Pos)
		typ := p.typ
		initExpr := c.checkExprExpecting(p.spec.Default, annotated(p.spec.Type, typ))

		// nonConstRef is the primary const-ness gate (it recognizes pure-call
		// initializers during pass1, before purity analysis runs, and — now
		// that all const shells are registered — no longer misfires on forward
		// references). ir.IsConst on the resolved IR is an additional acceptor
		// for forms nonConstRef cannot judge from the AST, notably a bare enum
		// member resolved against the declared type.
		if name := c.nonConstRef(p.spec.Default); name != "" && !ir.IsConst(initExpr) {
			c.error(p.decl.Pos, "const initializer references non-const %q", name)
		}

		initExpr = c.coerce(p.spec.Default, initExpr, typ, initSlot(p.decl.Pos))
		finalType := c.typeFromInit(typ, initExpr, *p.spec.Default.ExprPos())
		for _, v := range p.vars {
			v.Init = initExpr
			v.Type = finalType
			if v.Option {
				if why := ir.OptionUnwritable(c.pkg, finalType); why != "" {
					c.error(p.spec.Pos, "build option %q is %s, which a command line cannot write: an option is a bool, a number, a string or an enum of plain members", v.Name, why)
				}
			}
		}
		restore()
	}
}

// nonConstRef walks an expression and returns the name of the first
// non-const identifier found, or "" if the expression is const-safe.
func (c *checker) nonConstRef(e ast.Expr) string {
	if e == nil {
		return ""
	}
	switch x := e.(type) {
	case *ast.LiteralExpr, *ast.UnitLiteral:
		return ""
	case *ast.IdentExpr:
		if sym, ok := c.scope.Lookup(x.Name); ok {
			if v, ok := sym.(*ir.Var); ok && v.IsConst {
				return ""
			}
			// Enum/struct types are fine as identifiers.
			if _, ok := sym.(*ir.EnumDef); ok {
				return ""
			}
			if _, ok := sym.(*ir.StructDef); ok {
				return ""
			}
		}
		return x.Name
	case *ast.BinaryExpr:
		if name := c.nonConstRef(x.Left); name != "" {
			return name
		}
		return c.nonConstRef(x.Right)
	case *ast.UnaryExpr:
		return c.nonConstRef(x.Operand)
	case *ast.ParenExpr:
		return c.nonConstRef(x.Inner)
	case *ast.ConstExpr:
		// Trust the const() assertion; the post-purity check emits the
		// precise diagnostic if the operand turns out to be non-const.
		return ""
	case *ast.TernaryExpr:
		if name := c.nonConstRef(x.Cond); name != "" {
			return name
		}
		if name := c.nonConstRef(x.Then); name != "" {
			return name
		}
		return c.nonConstRef(x.Else)
	case *ast.MatchExpr:
		if name := c.nonConstRef(x.Subject); name != "" {
			return name
		}
		for _, arm := range x.Arms {
			for _, p := range arm.Patterns {
				if name := c.nonConstRef(p); name != "" {
					return name
				}
			}
			if name := c.nonConstRef(arm.Value); name != "" {
				return name
			}
		}
		return ""
	case *ast.ListExpr:
		for _, el := range x.Elements {
			if name := c.nonConstRef(el); name != "" {
				return name
			}
		}
		return ""
	case *ast.SelectExpr:
		return c.nonConstRef(x.Operand)
	case *ast.FormatExpr:
		return c.nonConstCallRef(&ast.CallExpr{Pos: x.Pos, Func: &ast.SelectExpr{Pos: x.Pos, Operand: x.Value, Field: "format"}, Args: x.Args})
	case *ast.InterpolationExpr:
		for _, part := range x.Parts {
			if name := c.nonConstRef(part); name != "" {
				return name
			}
		}
		return ""
	case *ast.StructExpr:
		for _, f := range x.Fields {
			if name := c.nonConstRef(f.Value); name != "" {
				return name
			}
		}
		return ""
	case *ast.CallExpr:
		return c.nonConstCallRef(x)
	}
	return ""
}

// isBuiltinTypeName reports whether name is a builtin type/conversion namespace
// (int, sized numerics, float, string, bool, duration, the string-repr structs,
// and the generic containers). Used by nonConstCallRef so a const initialized
// with any builtin cast — e.g. int32(5), float64(x), duration(1000) — or a
// type-namespace method — map.keys(m), string.length(s) — is recognized as
// const-safe.
//
// Neither half is a hand-maintained list: scalars come from the shared registry
// (ir/builtins.go), and the struct-backed types carry a #[builtin] mark on their
// stdlib declaration. Resolving the mark through scope also makes the check
// respect shadowing, so a user `struct color` is not a builtin conversion (D3).
func (c *checker) isBuiltinTypeName(name string) bool {
	sym, ok := c.scope.Lookup(name)
	if !ok {
		return false
	}
	if _, kind, ok := scalarOf(sym); ok && kind.IsConvertibleScalar() {
		return true
	}
	sd, ok := sym.(*ir.StructDef)
	if !ok {
		return false
	}
	return sd.Builtin.IsStringRepr() || sd.Builtin.IsGeneric()
}

// nonConstCallRef checks whether a call expression is const-safe.

func (c *checker) nonConstCallRef(x *ast.CallExpr) string {
	checkArgs := func() string {
		for _, a := range x.Args.Args {
			if arg, ok := a.(ast.Arg); ok {
				if name := c.nonConstRef(arg.Value); name != "" {
					return name
				}
			}
		}
		return ""
	}

	switch fn := x.Func.(type) {
	case *ast.IdentExpr:
		// A builtin conversion like int32(5) or duration(1000) stays const when
		// its arguments are const — checkArgs recurses into them.
		if c.isBuiltinTypeName(fn.Name) {
			return checkArgs()
		}
	case *ast.SelectExpr:
		if ident, ok := fn.Operand.(*ast.IdentExpr); ok {
			// Type-namespace methods (e.g., string.length("hi"), map.keys(m)).
			if c.isBuiltinTypeName(ident.Name) {
				return checkArgs()
			}
			// Namespace function calls (e.g., docs.Pages()).
			if sym, ok := c.scope.Lookup(ident.Name); ok {
				if _, ok := sym.(*ir.Namespace); ok {
					return checkArgs()
				}
			}
		}
		// Method on const-safe receiver (e.g., "hello".length()).
		if name := c.nonConstRef(fn.Operand); name == "" {
			return checkArgs()
		}
	}
	return "<function call>"
}

func (c *checker) registerVars(decl *ast.VarDecl) {
	for _, spec := range decl.Specs {
		var typ *ir.Type
		anyAt := c.holdAny(decl, func() { typ = c.varSpecType(spec.Pos, spec.Names, spec.Type, spec.Default) })
		var vars []*ir.Var
		for _, name := range spec.Names {
			if !c.claimVar(decl.Pos, name) {
				continue
			}
			v := &ir.Var{
				AST:  decl,
				Name: name,
				Type: typ,
				Pkg:  c.declPkg(),
			}
			c.applyMarks(decl, v)
			c.refuseVarHandlers(spec, name)
			c.declPkg().Vars = append(c.declPkg().Vars, v)
			c.bindDeclared(true, v)
			vars = append(vars, v)
		}
		if len(vars) > 0 {
			c.refuseAnyUnlessUnusable(anyAt, &vars[0].Foreign)
		}
		c.deferInit(decl.Pos, func() { c.checkVarInit(decl, spec, typ, vars) })
	}
}

// checkVarInit checks a package var's initializer and settles the type of
// every name the spec declares from it.
func (c *checker) checkVarInit(decl *ast.VarDecl, spec ast.VarSpec, typ *ir.Type, vars []*ir.Var) {
	var initExpr ir.Expr
	if spec.Default != nil {
		initExpr = c.checkExprExpecting(spec.Default, annotated(spec.Type, typ))
		// Capturing a context into a var would freeze the value and miss
		// reactive updates. Reject here; read the context at each use site.
		if _, ok := initExpr.(*ir.ContextRead); ok {
			c.error(decl.Pos, "context value cannot be captured into a local var (read at use site instead)")
		}
		initExpr = c.coerce(spec.Default, initExpr, typ, initSlot(decl.Pos))
		typ = c.typeFromInit(typ, initExpr, *spec.Default.ExprPos())
	} else if sd, ok := structDeclOf(typ); ok {
		// A struct var with no initializer is that struct's zero value,
		// `Counter{}`, whose fields hold their defaults. A host's own struct
		// is the host's zero, and stays uninitialized.
		initExpr = zeroStructLit(typ, sd)
	}
	for _, v := range vars {
		v.Type, v.Init = typ, initExpr
	}
}

// zeroStructLit is the initializer of a var of struct type writing none: the
// empty literal, or nil for a host's own struct or one with no fields.
func zeroStructLit(typ *ir.Type, sd *ir.StructDef) ir.Expr {
	if len(sd.Fields) == 0 || (sd.Foreign.Name != "" && !sd.Foreign.Marked) {
		return nil
	}
	return &ir.StructLit{Type: typ, Def: ir.RefTo(sd)}
}

// deferInit holds an initializer's check for checkPendingInits during pass1's
// registration, and runs it at once anywhere else.
func (c *checker) deferInit(pos ast.Pos, check func()) {
	if c.pendingInits == nil {
		check()
		return
	}
	*c.pendingInits = append(*c.pendingInits, pendingInit{pos, check})
}

// checkPendingInits checks what pass1 held back in pendingInits, each in the
// file it was written in, in the order written: a var's inferred type is what
// an initializer below it reads.
func (c *checker) checkPendingInits() {
	pending := c.pendingInits
	c.pendingInits = nil
	if pending == nil {
		return
	}
	for _, p := range *pending {
		restore := c.fileOf(p.pos)
		p.check()
		restore()
	}
}

// checkComponentVars type-checks initializers for component-level vars
// that were pre-registered in pass1, and infers types from initializers.
func (c *checker) checkComponentVars(decl *ast.VarDecl, comp *ir.Component) {
	for _, spec := range decl.Specs {
		typ := c.varSpecType(spec.Pos, spec.Names, spec.Type, spec.Default)
		var initExpr ir.Expr
		if spec.Default != nil {
			initExpr = c.checkExprExpecting(spec.Default, annotated(spec.Type, typ))
			// Capturing a context into a var would freeze the value and miss
			// reactive updates. Reject here; read the context at each use site.
			if _, ok := initExpr.(*ir.ContextRead); ok {
				c.error(decl.Pos, "context value cannot be captured into a local var (read at use site instead)")
			}
			initExpr = c.coerce(spec.Default, initExpr, typ, initSlot(decl.Pos))
			typ = c.typeFromInit(typ, initExpr, *spec.Default.ExprPos())
		} else if sd, ok := structDeclOf(typ); ok {
			// See registerVars: a struct var with no initializer is that
			// struct's zero value.
			initExpr = zeroStructLit(typ, sd)
		}
		for _, name := range spec.Names {
			for _, v := range comp.Vars {
				if v.Name == name {
					v.Type = typ
					v.Init = initExpr
					break
				}
			}
		}
	}
}

// checkComponentConsts type-checks initializers for component-level consts
// that were pre-registered in pass1, and infers types from initializers.
func (c *checker) checkComponentConsts(decl *ast.ConstDecl, comp *ir.Component) {
	for _, spec := range decl.Specs {
		typ := c.resolveType(spec.Type)
		var initExpr ir.Expr
		if spec.Default != nil {
			if name := c.nonConstRef(spec.Default); name != "" {
				c.error(decl.Pos, "const initializer references non-const %q", name)
			}
			initExpr = c.checkExprExpecting(spec.Default, annotated(spec.Type, typ))
			initExpr = c.coerce(spec.Default, initExpr, typ, initSlot(decl.Pos))
			typ = c.typeFromInit(typ, initExpr, *spec.Default.ExprPos())
		}
		for _, name := range spec.Names {
			for _, v := range comp.Vars {
				if v.Name == name {
					v.Type = typ
					v.Init = initExpr
					break
				}
			}
		}
	}
}

func (c *checker) registerFunc(f *ast.FuncDef) *ir.Func {
	// An override implements one declaration for one target and says which on
	// its own name, exactly as a component override does. It declares nothing
	// of its own, so it registers nothing here.
	if f.Target != nil {
		if c.inLibSource() {
			// As with a component override: a library package's belongs to the
			// target machinery, which resolves it in that package's own scope.
			return nil
		}
		c.userFuncOverrides = append(c.userFuncOverrides, f)
		return nil
	}
	var fn *ir.Func
	anyAt := c.holdAny(f, func() { fn = c.buildFunc(f) })

	// A macro declaration is not a function -- it is where a `#[...]` mark's
	// documentation and argument list are written, and a Go handler is what
	// runs -- but it is bound like one, because a mark resolves through the
	// scope like every other name. It used to be kept off the scope and looked
	// up in a table built by re-scanning the imports, which is why a package
	// could not use a macro it declared: its own declarations were never in
	// that table, though they were always in scope.
	//
	// The two reasons it was kept out are answered rather than avoided. A
	// program calling one is refused where a call is checked, by its type: a
	// macro answers ir.Macro, which nothing constructs and no value holds. And
	// a dot import of a package that dot-imports the mark's package does not
	// lift it on, because no package re-exports what it imported -- an importer
	// sees the export view mergePkgInto builds of a package's own declarations.
	if c.isMacroSig(fn.Return) {
		c.declPkg().Macros = append(c.declPkg().Macros, fn)
	} else if f.Name == "component" {
		// The grammar admits the keyword as a func's name for a mark to name
		// (`#[android.component]`); nothing else can, since a call cannot.
		c.error(f.Pos, "func component: only a macro may be named by a keyword; a call could not name it")
	}
	c.applyMarks(f, fn)
	c.refuseAnyUnlessUnusable(anyAt, &fn.Foreign)

	// A library's bodied function's purity starts pure until
	// finishDeclarations reads it off the body. A bodyless one is pure only
	// where it is declared `const func`, which buildFunc has already said --
	// nothing in the program says what a host does.
	if c.inLibSource() {
		if fn.Purity == ir.PurityUnknown && funcHasBody(f) {
			fn.Purity = ir.PurityPure
		}
	}

	// After the block above: the return type and purity it settles are part of
	// what gets published. A mistyped id is not an error here -- there is no
	// list for it to be absent from -- but RequireIntrinsicFallback catches one
	// when a backend has neither an emitter nor a `usable` body.
	c.afterMarks(func() {
		if fn.Intrinsic != "" {
			c.publishIntrinsic(fn)
		}
	})

	// Only free functions bind a file-scope name; a method's name lives under
	// its receiver, checked when it is attached there.
	claimed := true
	if !fn.IsMethod() {
		claimed = c.claimTopLevel(fn.Name, f.Pos, bindDecl, "")
	}

	if fn.IsMethod() {
		// A receiver naming a namespace rather than a type (i18n) has no
		// declaration to host it, and declareMethod says so.
		if prev := c.declareMethod(f.Pos, fn); prev != nil {
			c.reportDuplicateMethod(f.Pos, fn, prev, "type "+fn.RecvName())
			return nil
		}
		c.declPkg().Funcs = append(c.declPkg().Funcs, fn)
		return fn
	}

	c.declPkg().Funcs = append(c.declPkg().Funcs, fn)
	c.bindDeclared(claimed, fn)
	return fn
}

// stdlibHint returns a suffix naming the import that would bring name into
// scope, for a name the file did not resolve but the standard library
// declares. Missing that one import is the most common way a file fails to
// check, and "unknown component \"vbox\"" on its own does not say so.
func (c *checker) stdlibHint(name string) string {
	return c.stdlibHintFor(name, hintAny)
}

// hintRole is what the unresolved name was being read as, so the hint can
// prefer a package declaring that rather than the first package binding the
// name in any role at all. `time` is the case that forced this: sngl:i18n has
// a `time` formatter and sorts before sngl:time, so a missing import of the
// type was reported against the wrong package.
type hintRole int

const (
	hintAny hintRole = iota
	hintType
	hintComponent
)

// declaresAs reports whether pkg binds name in the role want.
func declaresAs(pkg *ir.Package, name string, want hintRole) bool {
	sym, ok := pkg.Symbols.Root.LookupLocal(name)
	if !ok {
		return false
	}
	switch want {
	case hintComponent:
		_, is := sym.(*ir.Component)
		return is
	case hintType:
		switch sym.(type) {
		case *ir.StructDef, *ir.EnumDef, *ir.UnitDef:
			return true
		}
		return false
	}
	return true
}

func (c *checker) stdlibHintFor(name string, want hintRole) string {
	// A macro is declared in lib/ but never registered as a function, so it is
	// never in scope: the only way to reach one is a `#[...]` mark. Saying so
	// beats "undefined", which is true but reads as a missing import.
	if uri := macroPackage(name); uri != "" {
		return fmt.Sprintf("; %s is a macro declared by sngl:%s — write it as a mark, not a call", name, uri)
	}
	if c.pkg == nil {
		return ""
	}
	// The hint is for user code. Loading the library to build one while the
	// library is itself loading would re-enter a package mid-load, which
	// libPkg reports as a cycle.
	if len(c.libs.loading) > 0 {
		return ""
	}
	// Search every lib package, not just std: the shapes moved to sngl:ui/draw,
	// and naming the wrong package is worse than saying nothing. Loading here
	// is on an error path only.
	// PublicPackages, not Packages: a hint names an import a program could
	// write, so the compiler's own tier and the per-target platform/language
	// packages are not candidates.
	// A package binding the name in the role asked for wins; one binding it in
	// some other role is the fallback, since it is still better than silence.
	var fallback string
	for _, libName := range lib.PublicPackages() {
		if libName == "builtin" {
			continue // ambient; a miss here is not a missing import
		}
		pkg := c.libPkg(libName)
		if _, ok := pkg.Symbols.Root.LookupLocal(name); !ok {
			continue
		}
		if want != hintAny && !declaresAs(pkg, name, want) {
			if fallback == "" {
				fallback = c.hintFor(name, libName, pkg)
			}
			continue
		}
		return c.hintFor(name, libName, pkg)
	}
	return fallback
}

// hintFor phrases the hint for a name this package declares, saying how to
// reach it rather than only which package has it.
func (c *checker) hintFor(name, libName string, pkg *ir.Package) string {
	// Already imported under an alias: the name is reachable, just not bare.
	for _, imp := range c.pkg.Imports {
		if imp.Pkg == pkg {
			if imp.Alias == "." {
				return ""
			}
			return fmt.Sprintf("; %s declares it, reach it as %s.%s", imp.Path, imp.Alias, name)
		}
	}
	alias := path.Base(libName)
	if _, taken := c.scope.Lookup(alias); taken {
		return fmt.Sprintf("; sngl:%s declares it, import it under an alias other than %s, which is already bound here", libName, alias)
	}
	return fmt.Sprintf("; sngl:%s declares it, add import %s \"sngl:%s\" and reach it as %s.%s", libName, alias, libName, alias, name)
}

// isLibraryNamespace reports whether name is in scope as a namespace bound to
// a package of the embedded library. Extension declarations (`component
// <ns>.X`) resolve their prefix this way rather than matching a fixed name, so
// the prefix is whatever alias the file imported the package under — and any
// library package can be extended, not only sngl:ui. A platform needs to
// style `draw.canvas` as much as it needs to style `std.vbox`.
func (c *checker) isLibraryNamespace(name string) bool {
	sym, ok := c.scope.Lookup(name)
	if !ok {
		return false
	}
	ns, ok := sym.(*ir.Namespace)
	if !ok || ns.Pkg == nil {
		return false
	}
	for _, pkg := range c.libs.pkgs {
		if ns.Pkg == pkg {
			return true
		}
	}
	return false
}

// claimComponentAPI holds a component's members to one name each: props,
// events, slots, vars, methods and the element ids its body declares are one
// namespace, because `c.<name>` and the body's own scope read from it together.
//
// A slot is in the namespace but is not a member: it is placed in the body
// rather than read off the component, so nothing resolves `c.<slot>`. It still
// claims its name, since a slot is resolved as a tag from anywhere in the body.
//
// An id declared inside a *descendant* component is deliberately absent. It is
// reachable from here as list[host], but the parent did not declare it -- were
// it a claim, renaming a var in a child would break its parent, and a library
// component's internal ids would land in every caller's namespace.
func (c *checker) claimComponentAPI(decl *ast.ComponentDecl, comp *ir.Component) {
	// Every component is asked and almost none collides, so the names are
	// sorted to find out before a map of positions is built to report one.
	names := make([]string, 0, len(comp.Props)+len(comp.Slots)+len(comp.Vars)+len(comp.Funcs))
	eachComponentClaim(decl, comp, func(name, _ string, _ ast.Pos) {
		if name != "" {
			names = append(names, name)
		}
	})
	slices.Sort(names)
	if len(slices.Compact(names)) == len(names) {
		return
	}
	type claimed struct {
		kind string
		pos  ast.Pos
	}
	seen := make(map[string]claimed, len(names))
	eachComponentClaim(decl, comp, func(name, kind string, pos ast.Pos) {
		if name == "" {
			return
		}
		if prev, dup := seen[name]; dup {
			article := "a"
			if strings.ContainsRune("aeiou", rune(prev.kind[0])) {
				article = "an"
			}
			c.error(pos, "%s %q on component %s: name is already declared as %s %s (at %s)",
				kind, name, comp.Name, article, prev.kind, prev.pos)
			return
		}
		seen[name] = claimed{kind, pos}
	})
}

// eachComponentClaim calls claim for each name claimComponentAPI holds to one
// meaning, in source order.
func eachComponentClaim(decl *ast.ComponentDecl, comp *ir.Component, claim func(name, kind string, pos ast.Pos)) {
	for _, pd := range decl.Props.Props {
		// A slot is a parameter whose type is a component type, and an event
		// one whose type is a function's; the collision message names what
		// the author wrote.
		kind := "prop"
		if pd.IsSlot() {
			kind = "slot"
		} else if comp.EventNamed(pd.Name) != nil {
			kind = "event"
		}
		claim(pd.Name, kind, pd.Pos)
	}
	for _, v := range comp.Vars {
		pos := decl.Pos
		if v.AST != nil {
			if p := v.AST.StmtPos(); p != nil {
				pos = *p
			}
		}
		kind := "var"
		if v.IsConst {
			kind = "const"
		}
		claim(v.Name, kind, pos)
	}
	for _, fn := range comp.Funcs {
		pos := decl.Pos
		if fn.AST != nil {
			pos = fn.AST.Pos
		}
		claim(fn.Name, "func", pos)
	}
	for _, ref := range collectElementRefIDs(decl.Body.Stmts) {
		claim(ref.name, "element id", ref.pos)
	}
}

type elementRef struct {
	name string
	pos  ast.Pos
}

// collectElementRefIDs returns every element id declared in a component body,
// in source order. Ids hide inside if/for branches and inside a node's block,
// and the `Comp() #id` call form declares one as much as `Comp #id { }` does.
// It does not descend into the components the body instantiates: those ids are
// their own declarations'.
func collectElementRefIDs(stmts []ast.Stmt) []elementRef {
	var out []elementRef
	var walk func(stmts []ast.Stmt)
	walk = func(stmts []ast.Stmt) {
		for _, s := range stmts {
			switch n := s.(type) {
			case *ast.VisualNode:
				if n.ID != "" {
					out = append(out, elementRef{n.ID, n.Pos})
				}
				// A component declaration in a node's block is a slot
				// population, which reads like a component declaration and is
				// scoped like one: the ids its body declares are its own, not
				// claims in this component's namespace, as a nested
				// declaration's are. So it is not descended into.
				walk(n.Block.Stmts)
			case *ast.CallStmt:
				if _, id, isElem := elementRefCallInfo(n.Call); isElem && id != "" {
					out = append(out, elementRef{id, n.Pos})
				}
			default:
				for _, b := range ast.BranchBlocks(n) {
					walk(b.Stmts)
				}
			}
		}
	}
	walk(stmts)
	return out
}

// buildSlotDecl resolves one slot declaration: a parameter whose type is a
// component type.
func (c *checker) buildSlotDecl(pd ast.Param, ct *ast.ComponentType, rest bool) *ir.SlotDecl {
	slot := &ir.SlotDecl{Name: pd.Name, Rest: rest, Const: pd.Const, Doc: pd.Doc()}
	if ct.Tree != nil {
		slot.Content, slot.Card = c.resolveSlotContent(ct.Tree)
	}
	if w := ast.SlotWrapper(pd.Type); w != nil {
		if rest {
			// The rest slot is inserted exactly once, so each #id its bare
			// children carry names one node of the caller's. A slot the body
			// may leave out or repeat is a named one, whose population is a
			// namespace of its own.
			c.error(w.Pos, "rest slot %q is inserted exactly once, so it takes no %s[…]: declare a named slot, `%s %s[component …]`, and populate it by name", pd.Name, w.Name, pd.Name, w.Name)
		}
		// Kept on a refused rest slot too, so its body is not reported again
		// for inserting it the way it was declared.
		slot.Inserts = c.slotInserts(w)
	}
	for i, p := range ct.Params {
		if vt, ok := p.Type.(*ast.VariadicType); ok {
			c.error(vt.Pos, "slot %q takes no `...`: the block written at an insertion is its fallback, so an insertion has no bare children to collect; declare a component entry, `%s component`, and populate it by name at the insertion", pd.Name, cmp.Or(p.Name, "content"))
			continue
		}
		if entry, ok := p.Type.(*ast.ComponentType); ok {
			if p.Name == "" {
				c.error(entry.Pos, "a component entry of slot %q needs a name: the insertion populates it by name", pd.Name)
				continue
			}
			e := c.buildSlotDecl(ast.Param{Name: p.Name, Pos: entry.Pos}, entry, false)
			e.Index = i
			slot.Slots = append(slot.Slots, e)
			continue
		}
		slot.Params = append(slot.Params, &ir.Param{Name: p.Name, Type: c.resolveType(p.Type)})
	}
	if pd.Default != nil {
		c.error(pd.Pos, "slot %q takes no default value: what fills it is written at the call site", pd.Name)
	}
	if !rest {
		return slot
	}
	// A rest slot may be scoped, and what reaches its parameters is the
	// population written by name -- `component content(v) { … }` -- and only
	// that. Children written bare have no binding site, and the declaration's
	// own names are not one: a spread has nowhere to write a name, so there
	// is nothing there to collect the arguments into and a caller that wants
	// them switches forms. Reading them off the declaration instead would
	// make a parameter appear in a body that never named it.
	//
	// A second, unscoped rest slot for the bare case is not the way out
	// either: a component declares at most one, so bare children would have
	// nowhere unambiguous to land.
	return slot
}

func (c *checker) registerComponent(comp *ast.ComponentDecl) {
	c.registerComponentDecl(comp, false)
}

// registerComponentDecl builds and registers one component declaration.
func (c *checker) registerComponentDecl(comp *ast.ComponentDecl, bodyLocal bool) *ir.Component {
	// An override implements one declaration for one target, and says which
	// target on its own name: `component ui.button[platform](…) { ... }`.
	// It is not a declaration of its own, so it registers nothing here --
	// collectUserOverrides merges it into the declaration it names, after
	// pass1 has registered everything it might name.
	//
	// A parens form with nothing in them and no target is neither:
	// android.sngl writes `component ui.X() { body }`, whose body the
	// platform reads itself. An override may write `()` too, and names
	// its target.
	bare := comp.Target == nil && comp.HasParens && len(comp.Props.Props) == 0 && comp.ChildrenType == nil
	// An override merges into a declaration registered elsewhere in the
	// package, so there is nothing body-scoped for one to land on.
	if bodyLocal && (comp.Target != nil || strings.IndexByte(comp.Name, '.') > 0) {
		c.error(comp.Pos, "an override may only be written at the root of a file")
		return nil
	}
	if comp.Target != nil {
		if c.inLibSource() {
			// A library package's overrides belong to mergeTargetExtensions,
			// which resolves each one in that package's own scope -- where the
			// target's namespace is bound. Collecting them here would resolve
			// `[android.platform]` later and elsewhere, with no `android` in
			// scope to resolve it against.
			return nil
		}
		c.userOverrides = append(c.userOverrides, comp)
		return nil
	}
	if dot := strings.IndexByte(comp.Name, '.'); dot > 0 && !bare {
		namespace := comp.Name[:dot]
		if !c.isLibraryNamespace(namespace) {
			c.error(comp.Pos, "extension namespace %q is not an imported library package; import it, e.g. import %s %q", namespace, namespace, "sngl:ui")
			return nil
		}
		// Naming another package's declaration is only meaningful as an
		// override of it, and an override names its target.
		c.error(comp.Pos, "override %q must name the target it implements, e.g. component %s[html.platform]", comp.Name, comp.Name)
		return nil
	}

	// The parameters are in scope for what the declaration writes after its
	// name: a prop's type, an event's payload, a slot's content. The scope is
	// closed again before the component is bound and its body collected --
	// those declare into the package, and a name declared while this scope is
	// open would go away with it.
	popTypeParams := pushTypeParams(c, comp.TypeParams)

	irComp := &ir.Component{
		AST:        comp,
		Name:       comp.Name,
		Pkg:        c.declPkg(),
		Bodyless:   !comp.Body.IsDefined(),
		Const:      comp.Const,
		TypeParams: c.resolveTypeParams(comp.TypeParams),
		Builtin:    c.stampBuiltinKind(comp.Attrs),
	}

	// The declaration names itself in its own signature as a function's
	// parameter may name its own struct: a GTK signal hands its handler the
	// widget it fired on, `@toggled(self GtkCheckButton)`. It is bound for the
	// signature only, for the reason the type parameters' scope closes below,
	// and only where the name finds nothing else: a declaration shadowing one
	// -- a component called `list` -- still means the one it shadows there.
	c.pushScope()
	if _, taken := c.scope.Lookup(comp.Name); !taken {
		_ = c.scope.Declare(irComp)
		// A component naming itself as its family is data, and is read off
		// the source before its signature resolves: a slot of its own type,
		// the tree a record may be, names a data family there (bindFamily).
		// Where the name already finds something, that is what it means.
		if nt, ok := comp.ChildrenType.(*ast.NamedType); ok && nt.Package == "" && nt.Name == comp.Name && len(nt.TypeArgs) == 0 {
			irComp.Data = true
		}
	}
	var restSlot *ast.Param
	for _, pd := range comp.Props.Props {
		if ct, rest, isSlot := ast.SlotType(pd.Type); isSlot {
			if rest {
				if restSlot != nil {
					c.error(pd.Pos, "component %s declares a second rest slot %q: the children written bare go to one (%q is at %s)",
						comp.Name, pd.Name, restSlot.Name, restSlot.Pos)
				} else {
					first := pd
					restSlot = &first
				}
			}
			irComp.Slots = append(irComp.Slots, c.buildSlotDecl(pd, ct, rest))
			continue
		}
		typ := c.resolveType(pd.Type)
		if isEventType(typ, pd) {
			evt := ir.EventOf(pd.Name, typ)
			evt.Doc = pd.Doc()
			c.applyParamMarks(pd, evt)
			irComp.Props = append(irComp.Props, evt)
			continue
		}
		prop := &ir.Prop{
			Name:           pd.Name,
			Type:           typ,
			Const:          pd.Const,
			Doc:            pd.Doc(),
			DefaultWritten: pd.Default != nil,
		}
		c.applyParamMarks(pd, prop)
		c.checkConstProp(pd, prop)
		// A prop with neither an annotation nor a default says nothing
		// about what it takes.
		if prop.Type.Kind == ir.TypeInvalid && pd.Type == nil && pd.Default == nil {
			c.error(pd.Pos, "type annotation or default required for parameter %q", pd.Name)
		}
		// Default is checked later in checkComponentBody when scope is
		// ready.
		irComp.Props = append(irComp.Props, prop)
	}

	// After the props, which a component's marks may name (#[wildcard]'s
	// `into`).
	c.applyMarks(comp, irComp)
	if comp.ChildrenType != nil {
		c.familyPosition++
		irComp.ChildrenType = c.resolveType(comp.ChildrenType)
		c.familyPosition--
	}
	named := c.bindFamily(comp, irComp, c.declPkg())
	c.bindDataFamily(irComp)
	c.afterMarks(func() {
		// The converse of the rule reportBodylessComponents applies:
		// #[intrinsic] answers where a bodyless component's render comes
		// from, so a body beside one is emitted by nobody and read by nobody
		// -- the platform renders the declaration, and isPrimitiveComponent
		// exempts it from inlining precisely so that can happen. `{}` is
		// refused along with the rest, because it says the component renders
		// nothing, which is the one thing an intrinsic never does.
		if irComp.Intrinsic != "" && !irComp.Bodyless {
			c.error(comp.Pos, "component %q is #[intrinsic(%q)] and has a body: the platform renders it from the declaration, so the body would be emitted by nobody and read by nobody",
				comp.Name, irComp.Intrinsic)
		}
		// A native mark says the same of a host's widget: the declaration is
		// that identifier, and a body beside it would be a second render.
		if irComp.IsNative() && !irComp.Bodyless {
			c.error(comp.Pos, "component %q is the host's %s and has a body: the platform renders it from the declaration, so the body would be emitted by nobody and read by nobody",
				comp.Name, irComp.Foreign.Name)
		}
		c.finishFamilyMarks(comp, irComp, named)
	})
	c.finishRestSlot(irComp)
	c.popScope()
	popTypeParams()

	c.pushScope()
	bodyTypeScope := c.scope
	nestedFuncs := c.collectComponentDecls(comp, irComp)
	c.popScope()

	c.declPkg().Components = append(c.declPkg().Components, irComp)
	bound := true
	if bodyLocal {
		c.bodyComps = append(c.bodyComps, irComp)
		c.declare(comp.Pos, irComp)
	} else {
		bound = c.claimTopLevel(irComp.Name, comp.Pos, bindDecl, "")
		c.bindDeclared(bound, irComp)
	}
	// A wildcard is noted in the scope a symbol binds in, and its mark may
	// run after the binding: the scope is told again once it has.
	if bindScope := c.scope; bound {
		c.afterMarks(func() { bindScope.NoteWildcard(irComp) })
	}

	// The component's type parameters travel with its methods, which is what
	// puts them in scope for a signature and a body resolved from here: this
	// is past popTypeParams, and the pop cannot move -- a name declared while
	// a type-parameter scope is open goes away with it.
	// buildFunc pushes what it is handed, so handing it the parameters is the
	// same fix collectComponentDecls makes for a body `var`.
	c.scope = bodyTypeScope
	irComp.Funcs = c.registerNestedMethods(irComp.Name, comp.TypeParams, nestedFuncs)
	c.popScope()
	c.claimComponentAPI(comp, irComp)
	return irComp
}

// collectComponentDecls walks a component body for nested declarations,
// recording struct/enum/unit/component decls on irComp.BodyDecls and attaching
// vars and consts to irComp. The nested func defs are returned rather than
// registered, because the caller decides what receiver they get.
//
// checkComponentBody declares comp.Vars into the body scope, so a component
// whose body is checked must have been through here first.
func (c *checker) collectComponentDecls(comp *ast.ComponentDecl, irComp *ir.Component) []*ast.FuncDef {
	var nestedFuncs []*ast.FuncDef
	for _, stmt := range comp.Body.Stmts {
		switch s := stmt.(type) {
		case *ast.StructDef, *ast.EnumDef, *ast.UnitDef, *ast.ComponentDecl:
			if sym := c.registerBodyDecl(s, irComp.Name); sym != nil {
				irComp.BodyDecls = append(irComp.BodyDecls, sym)
				c.noteBodyOwner(irComp, sym)
			}
		case *ast.ConstDecl, *ast.VarDecl:
			// A state declaration's annotation may name the component's type
			// parameters -- `var last T` is most of what a generic component
			// is for -- so they are in scope for the resolve. Pushed here
			// rather than around the whole loop because the other three cases
			// register into the package, and a name declared while a
			// type-parameter scope is open goes away with it.
			popTypeParams := pushTypeParams(c, comp.TypeParams)
			irComp.Vars = append(irComp.Vars, c.collectComponentVarDecl(stmt)...)
			popTypeParams()
		case *ast.FuncDef:
			nestedFuncs = append(nestedFuncs, s)
		}
	}
	return nestedFuncs
}

// resolveTypeQuietly resolves te and reports nothing: for a declaration whose
// annotation is resolved again, and reported, where it is checked. A
// component's var is registered before its body is read and checked with it,
// and resolving it loudly in both said everything wrong with its type twice.
func (c *checker) resolveTypeQuietly(te ast.TypeExpr) (t *ir.Type) {
	c.quietly(func() { t = c.resolveType(te) })
	return t
}

// checkExprQuietly checks e and reports nothing, for a read of its type ahead
// of the check that reports it: a type parameter bound from an argument, a
// name tested for what it denotes. Checked loudly in both, everything wrong
// with the expression was said twice.
func (c *checker) checkExprQuietly(e ast.Expr) (out ir.Expr) {
	c.quietly(func() { out = c.checkExpr(e) })
	return out
}

// quietly runs f and drops whatever it reported.
func (c *checker) quietly(f func()) {
	n := len(c.diags)
	f()
	c.diags = c.diags[:n]
}

// collectComponentVarDecl builds the pre-registered ir.Vars for one component
// body var/const declaration. Split out of collectComponentDecls because a
// platform extension body is collected on its own (checkPendingExtensions),
// where only the state declarations travel with the body — the struct/enum/unit
// hoisting and nested funcs of a full component body do not.
//
// Returns nil for any other statement.
func (c *checker) collectComponentVarDecl(stmt ast.Stmt) []*ir.Var {
	var out []*ir.Var
	switch s := stmt.(type) {
	case *ast.ConstDecl:
		for _, spec := range s.Specs {
			typ := c.resolveTypeQuietly(spec.Type)
			for _, name := range spec.Names {
				v := &ir.Var{AST: s, Name: name, Type: typ, IsConst: true}
				c.applyMarks(s, v)
				c.refuseBodyOption(spec.Pos, v)
				out = append(out, v)
			}
		}
	case *ast.VarDecl:
		for _, spec := range s.Specs {
			typ := c.resolveTypeQuietly(spec.Type)
			for _, name := range spec.Names {
				v := &ir.Var{AST: s, Name: name, Type: typ}
				// A mark means the same thing wherever the declaration sits.
				// Skipping this is how a macro written on a component-local
				// var did nothing and said nothing, while the same mark on the
				// same form at top level was an error.
				c.applyMarks(s, v)
				c.refuseVarHandlers(spec, name)
				out = append(out, v)
			}
		}
	}
	return out
}

func (c *checker) registerRootVisualNode(vn *ast.VisualNode) {
	name := visualNodeTarget(vn)
	switch kind, _ := c.builtinNode(name); kind {
	case ir.BuiltinCLink:
		// A library's is checked in the library's own load
		// (loadStdlibPackage), its sources read from the library.
		c.cLinks = append(c.cLinks, vn)
	case ir.BuiltinGenScheme:
		// Library source is not body-checked; the library's own plugins are
		// checked as packages of their own when a scheme asks for one.
		if !c.inLibSource() {
			c.genSchemes = append(c.genSchemes, vn)
		}
	case ir.BuiltinGenInputs:
		// A library package's -- a target serving generated source -- is not
		// checked: library source is registered here and not body-checked,
		// and pass2 would check it in the program's scope, where the
		// library's imports are not. The store holding the file reads it.
		if !c.inLibSource() {
			c.genInputs = append(c.genInputs, vn)
		}
	default:
		// An ordinary visual node at the top level is the package's own body:
		// what the program renders, with the package's vars as its state. Held
		// until pass2, because it reads declarations pass1 is still making.
		c.pendingPkgBody = append(c.pendingPkgBody, ast.Stmt(vn))
	}
}

// directiveCallStmt is a gen.scheme or a c.link written as a call -- neither
// has a block -- as the node it is, or nil when s is something else.
func (c *checker) directiveCallStmt(s *ast.CallStmt) *ast.VisualNode {
	if s.Call.ID != "" {
		return nil
	}
	target, ok := s.Call.Func.(ast.TargetExpr)
	if !ok {
		return nil
	}
	vn := &ast.VisualNode{Pos: s.Call.Pos, Target: target, Args: s.Call.Args}
	if k := c.builtinNodeKind(visualNodeTarget(vn)); k != ir.BuiltinGenScheme && k != ir.BuiltinCLink {
		return nil
	}
	// Where the name starts, as a node's position is.
	e := ast.Expr(s.Call.Func)
	for {
		sel, ok := e.(*ast.SelectExpr)
		if !ok {
			break
		}
		e = sel.Operand
	}
	if p := e.ExprPos(); p != nil && p.IsValid() {
		vn.Pos = *p
	}
	return vn
}

// inStmtFile runs f in the file st was written in: the package body gathers
// every file's root statements, and checked in whichever file scope pass1
// ended on, one file's statements resolved against another's imports.
func inStmtFile(c *checker, st ast.Stmt, f func()) {
	if p := stmtPos(st); p != nil {
		defer c.fileOf(*p)()
	}
	f()
}

// hoistPackageBodyIDs declares every #id the package body writes in the
// package's own scope, at the count an `if` or a `for` around it confers, and
// before anything else is checked: a node at the root of a file is the
// package's, so a package func, a component body and every other root
// statement reach it, as a window's handle always was. A window's body hoists
// like any node's -- what a sibling window renders is one node, not an
// option, every target holding every window in one process or one document.
//
// Held to the package's own rule first, one name and one meaning: a plain id
// -- one under no `if` or `for` -- is a declaration of the package, so one
// naming what the package already declares is that name declared twice, and
// two nodes writing one are a duplicate, reported at the second. An id under
// an `if` or a `for` is counted and declined to, as in a component body.
func (c *checker) hoistPackageBodyIDs() {
	seen := map[string]ast.Pos{}
	claim := func(id string, pos ast.Pos) {
		if id == "" {
			return
		}
		if prev, dup := seen[id]; dup {
			c.error(pos, "duplicate id %q: a node's #id at the root of a file is the package's, and the node at %s declares it", id, prev)
			return
		}
		seen[id] = pos
		if sym, ok := c.scope.LookupLocal(id); ok {
			if v, isVar := sym.(*ir.Var); !isVar || !v.NodeHandle {
				c.error(pos, "%s is already declared in this scope", id)
			}
		}
	}
	var plain func(stmts []ast.Stmt)
	plain = func(stmts []ast.Stmt) {
		for _, s := range stmts {
			switch n := s.(type) {
			case *ast.VisualNode:
				claim(n.ID, n.Pos)
				plain(n.Block.Stmts)
			case *ast.ComponentDecl:
				plain(n.Body.Stmts)
			case *ast.CallStmt:
				if _, id, isElem := elementRefCallInfo(n.Call); isElem {
					if p := stmtPos(n); p != nil {
						claim(id, *p)
					}
				}
			}
		}
	}
	for _, st := range c.pendingPkgBody {
		inStmtFile(c, st, func() {
			plain([]ast.Stmt{st})
			c.declareNodeIDsStmt(st, nil)
		})
	}
}

// checkPackageBody checks the visual nodes written at the package's top level
// into c.pkg.Body.
//
// The package is a state owner like a component (ir.Owners): its vars are the
// state this body reads, and they are already bound at file scope by pass1,
// and its node ids by hoistPackageBodyIDs, so unlike checkComponentBody there
// is nothing to declare here.
func (c *checker) checkPackageBody() {
	if len(c.pendingPkgBody) == 0 {
		return
	}
	c.pushScope()
	defer c.popScope()
	for _, st := range c.pendingPkgBody {
		inStmtFile(c, st, func() { c.preSpecializeHandles(st, true) })
	}
	c.once = true
	defer func() { c.once = false }()
	for _, st := range c.pendingPkgBody {
		inStmtFile(c, st, func() {
			if checked := c.checkStmt(st); checked != nil {
				c.pkg.Body = append(c.pkg.Body, checked)
			}
		})
	}
	// The package body is a slot like any other, and the tree it accepts is
	// what makes a window top-level: no rule names the construct, so a
	// component whose own family is the root one renders windows
	// conditionally and an `if` at the root goes on working.
	c.collectArtifacts(c.pkg.Body)
	if pos := firstStmtPos(c.pendingPkgBody); c.rootFamily != nil {
		// No owner: the package body is the one position in a program that is
		// not inside a component, so a slot insertion cannot be written there.
		body := c.pkg.Body
		c.deferFamilyCheck(func() {
			c.checkFamilyMembership(nil, pos, body, c.rootFamily, "at the root of a file")
		})
	}
}

// firstStmtPos is where a block starts, for a diagnostic about the block
// rather than about one statement in it.
func firstStmtPos(stmts []ast.Stmt) ast.Pos {
	for _, s := range stmts {
		if p := stmtPos(s); p != nil {
			return *p
		}
	}
	return ast.Pos{}
}

// builtinNodeKind resolves name, through the current scope, to the #[builtin]
// node kind it denotes — i.e. whether a visual node with this target is one of
// the compiler's own constructs (window/timer/slot/boundary) rather than an
// ordinary node instance. Returns BuiltinNone for anything else.
//
// Going through the scope chain rather than comparing against literal names is
// what makes these built-ins shadowable (design doc D3): a user
// `component timer` resolves first and is treated as an ordinary component.
// Qualified targets (`sngl.timer`) are never built-in nodes, matching the
// bare-name-only behavior this replaces.
func (c *checker) builtinNodeKind(name string) ir.BuiltinKind {
	kind, _ := c.builtinNode(name)
	return kind
}

// builtinNode is builtinNodeKind plus the declaration the kind was read off.
//
// A built-in node's props are that declaration's, so the builder that
// hand-picks the ones it cares about needs it to say which names exist at all.
func (c *checker) builtinNode(name string) (ir.BuiltinKind, *ir.Component) {
	sym, ok := c.resolveComponentSymbol(name)
	if !ok {
		return ir.BuiltinNone, nil
	}
	comp, ok := sym.(*ir.Component)
	if !ok || !(comp.Builtin.IsNode() || comp.Builtin.IsDirective()) {
		return ir.BuiltinNone, nil
	}
	return comp.Builtin, comp
}

// resolveComponentSymbol resolves a visual-node target — bare "Foo" or
// qualified "ns.Foo" — to the symbol it was declared as.
func (c *checker) resolveComponentSymbol(name string) (ir.Symbol, bool) {
	if name == "" {
		return nil, false
	}
	nsName, field, qualified := strings.Cut(name, ".")
	if !qualified {
		return c.scope.Lookup(name)
	}
	sym, ok := c.scope.Lookup(nsName)
	if !ok {
		return nil, false
	}
	ns, ok := sym.(*ir.Namespace)
	if !ok || ns.Pkg == nil {
		return nil, false
	}
	return packageComponent(ns.Pkg, field)
}

// packageComponent is the component a package declares under name, or covers
// with a wildcard. Not one in scope where it was declared: every package's
// root reaches sngl:builtin, so `ui.boundary` resolved to the built-in.
func packageComponent(pkg *ir.Package, name string) (ir.Symbol, bool) {
	if _, own := pkg.Symbols.LookupMember(name); !own && len(pkg.Symbols.Root.WildcardMatches(name)) == 0 {
		return nil, false
	}
	return pkg.Symbols.LookupRootComponent(name)
}

// visualNodeTarget extracts the target name from a VisualNode.
// Returns "name" for bare identifiers and "pkg.Name" for qualified targets
// (e.g. html.div, docui.Sidebar).
func visualNodeTarget(vn *ast.VisualNode) string { return vn.TargetName() }

// pkgProvider is satisfied by both ir.Platform and ir.Language.
type pkgProvider interface {
	Description() string
}

// importablePackages names every package this check could import: the public
// lib/ tiers, plus the package each configured target serves for itself. A
// target's package is not under lib/, so a list read from there alone would
// omit every one of them from the hint.
func (c *checker) importablePackages() []string {
	out := lib.PublicPackages()
	if c.cfg != nil {
		for _, p := range c.cfg.Platforms {
			out = append(out, "platform/"+p.PlatformIdentifier())
		}
		for _, l := range c.cfg.Languages {
			out = append(out, "language/"+l.LanguageIdentifier())
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// lookupTargetIn finds a registered target of one tier by name.
//
// The tier is not decoration. The two share a namespace -- nothing stops a
// language and a platform from both being called `go` -- so a search that
// falls through from one to the other answers a question nobody asked: it made
// hasLibPkg("platform/go") true for a language, which loaded golang.sngl a
// second time under a name it does not have and left a macro it declares
// reporting whichever load resolved it.
func (c *checker) lookupTargetIn(name string, kind ir.BuiltinKind) pkgProvider {
	if c.cfg == nil {
		return nil
	}
	if kind == ir.BuiltinFamilyLanguage {
		for _, l := range c.cfg.Languages {
			if l.LanguageIdentifier() == name {
				return l
			}
		}
		return nil
	}
	for _, p := range c.cfg.Platforms {
		if p.PlatformIdentifier() == name {
			return p
		}
	}
	return nil
}

func findField(sd *ir.StructDef, name string) *ir.StructField {
	for _, f := range sd.Fields {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// buildErrorBoundary builds an ir.ErrorBoundary from an errorBoundary visual
// node. The @error handler is required and is type-checked with the payload
// defaulted on its parameter. Children are type-checked as a sub-block.
func (c *checker) buildErrorBoundary(vn *ast.VisualNode, comp *ir.Component) *ir.ErrorBoundary {
	eb := &ir.ErrorBoundary{AST: vn}
	c.validateVisualNodeProps(vn, comp)
	for _, a := range vn.Args.Args {
		eh, ok := a.(ast.EventHandler)
		if !ok || eh.Name != "error" {
			continue
		}
		eb.Handler = c.buildErrorHandler(&eh)
	}
	// The fallback population is peeled off before the children are checked,
	// the way checkSlotPopulations does it for an ordinary node: what is left
	// in the block is the rest slot's content.
	//
	// Which slot the fallback is comes from the declaration's shape and not
	// from its name: the marked component declares one rest slot for the
	// content and one named slot for the fallback, so the named one is it.
	// The library is free to call it something else.
	slots, rest := c.checkSlotPopulations(vn, comp)
	eb.FailedSlot = fallbackSlotName(comp)
	if sc := slots[eb.FailedSlot]; sc != nil {
		eb.Failed = sc.Body
	}
	// The content may also be populated by name, like any rest slot. Read it
	// here rather than only reading what was left bare: checkSlotPopulations
	// peels a named population out of the block, so a boundary written that
	// way checked clean and rendered nothing at all.
	var named []ir.Stmt
	if r := comp.RestSlot(); r != nil {
		if sc := slots[r.Name]; sc != nil {
			named = sc.Body
		}
	}
	switch {
	case eb.Handler == nil && len(eb.Failed) == 0:
		// Either half is enough, and neither is not: a boundary that does not
		// report and does not replace catches the error and does nothing with
		// it, which is a silent swallow written as if it handled something.
		c.error(vn.Pos, "%s requires an @error handler, a %s slot, or both", visualNodeTarget(vn), eb.FailedSlot)
	case eb.Handler == nil:
		// A fallback with nothing to run still needs a handler, and needs one
		// here rather than at the lowering that fills it in: analyzeErrors
		// resolves every raise beneath this node to the nearest boundary that
		// has one, and it runs at the end of this check. Synthesized later,
		// the raise had already resolved past the boundary to the platform's
		// default and the fallback never showed.
		eb.Handler = &ir.Func{}
	}
	eb.Children = c.checkBlockIR(&rest)
	if len(named) > 0 {
		// Both is the double population checkSlotPopulations already reported.
		eb.Children = append(eb.Children, named...)
	}
	// A boundary belongs to no family and hosts whatever it was handed --
	// `component boundary[T any](content ...component T, failed component T) T`.
	// Nothing at the call site names T, so the content binds it: the first
	// child that belongs to a family says which, and the rest are held to
	// that. An empty boundary binds nothing, and has nothing to check.
	//
	// `failed` is held to the same T, since it stands where the content
	// stood -- and to the content's answer rather than to its own, so a
	// boundary around widgets cannot fall back to a shape. A boundary with no
	// content takes T from the fallback instead, which is the only thing left
	// to take it from.
	where := "in " + visualNodeTarget(vn)
	owner, at := c.currentComponent, vn.Pos
	c.deferFamilyCheck(func() {
		want := childrenFamily(eb.Children)
		if want == nil {
			want = childrenFamily(eb.Failed)
		}
		c.checkFamilyMembership(owner, at, eb.Children, want, where)
		c.checkFamilyMembership(owner, at, eb.Failed, want, where)
	})
	return eb
}

// fallbackSlotName is the boundary's one non-rest slot: what it renders in
// place of its content once it has caught. Empty when the declaration has no
// such slot, which is a boundary that can only report.
func fallbackSlotName(comp *ir.Component) string {
	if comp == nil {
		return ""
	}
	for _, s := range comp.Slots {
		if !s.Rest {
			return s.Name
		}
	}
	return ""
}

// checkStructFieldDefaults fills in each struct field's default now that the
// scope holds everything a default may refer to. Declaration time installs a
// placeholder, because a default can name a constant declared further down;
// nothing replaced it, so `struct P { x int = 7 }` carried a default no
// consumer could read and `P{}` had no x at all.
func (c *checker) checkStructFieldDefaults() {
	for _, sd := range c.declPkg().Structs {
		c.fillStructFieldDefaults(sd)
	}
}

// fillStructFieldDefaults checks each declared default against its field type
// and stores it, replacing the placeholder installed at declaration time.
func (c *checker) fillStructFieldDefaults(sd *ir.StructDef) {
	if sd == nil || sd.AST == nil {
		return
	}
	defer c.fileOf(sd.AST.Pos)()
	byName := make(map[string]*ir.StructField, len(sd.Fields))
	for _, f := range sd.Fields {
		byName[f.Name] = f
	}
	for _, f := range sd.AST.Fields() {
		if f.Default == nil {
			continue
		}
		for _, name := range f.Names {
			// By name rather than by position: one AST group declares several
			// names, and a rejected duplicate leaves the two lists a different
			// length, which silently gave a field its neighbor's default.
			if field, ok := byName[name]; ok {
				field.Default = c.checkExprAs(f.Default, field.Type, slot{pos: *f.Default.ExprPos(), mismatch: func(want, got string) string {
					return "default value type " + got + " does not match field type " + want
				}})
			}
		}
	}
}

// pass2 checks the program's package: the declarations every package has,
// then what only a program has -- its tests, its package body, its build
// directive and plugins -- and then the analyzes over all of it.
//
// A library package gets the two declaration halves and nothing between them
// (loadStdlibPackage). One checker, two entry points: what differs is what a
// package is made of, not how a declaration is checked.
func (c *checker) pass2() {
	c.hoistPackageBodyIDs()

	owned := c.checkDeclarationBodies(c.pkg, c.pendingExtensionComps())
	// Every program component's body has been read, so every override
	// waiting on one has been too; one whose declaration no walk reached is
	// still an override, and is checked rather than dropped.
	for _, comp := range c.pkg.Components {
		c.checkLateOverrides(comp)
	}

	// A test reads a component's vars through `c.<var>`, and an unannotated
	// var has no type until the body declaring it has been checked; nothing
	// calls a test, so nothing needs its body earlier.
	for _, fn := range c.pkg.Funcs {
		if fn.IsTest && !owned[fn] && !c.isNested(fn) {
			c.checkFuncBody(fn)
		}
	}
	c.reportBodylessComponents()

	c.checkPackageBody()
	c.checkGenInputs()
	c.checkGenSchemes()
	c.checkCLinks()
	c.reportUnlinkedCNativeCalls()
	c.checkCStaticArgs()
	c.checkGenericCodecs()
	c.checkOwnedReleases()

	// Every body has now been read, which is what a family read off one waits
	// for -- and every membership check waits for that in turn. A library
	// names its family, so only a program infers one.
	c.inferComponentFamilies()

	c.finishDeclarations(c.pkg)
	c.refuseBuilderState()
}

// hasDeclaredBody reports whether fn has a body of its own to analyze: one
// written in source, or the block a synthesized func was built with.
func hasDeclaredBody(fn *ir.Func) bool {
	if fn.AST == nil {
		return len(fn.Block) > 0
	}
	return funcHasBody(fn.AST)
}

// pendingExtensionComps is the base of every override the program declares.
// An override's base need not be the program's: one of a library component is
// declared elsewhere, so pkg.Components omits it.
func (c *checker) pendingExtensionComps() []*ir.Component {
	out := make([]*ir.Component, 0, len(c.pendingExtensions))
	for _, pe := range c.pendingExtensions {
		out = append(out, pe.comp)
	}
	return out
}

// checkDeclarationBodies checks the body of every function and component pkg
// declares, and returns the funcs whose body a component's
// check owns. extra names components outside pkg whose funcs are owned the
// same way.
func (c *checker) checkDeclarationBodies(pkg *ir.Package, extra []*ir.Component) map[*ir.Func]bool {
	// Pre-pass: check component nested-method bodies so their return types
	// are inferred before any top-level func body that calls them (test
	// funcs frequently invoke `c.foo()` on a component instance). The full
	// component body (visual nodes, initializer refinement) is still done
	// later via checkComponentBody — this pre-pass only resolves method
	// signatures and Block IRs.
	for _, comp := range pkg.Components {
		c.preCheckComponentMethods(comp)
	}

	c.checkStructFieldDefaults()

	// Check function bodies. Skip funcs whose body is checked inside
	// checkComponentBody — that includes (a) plain nested funcs and methods
	// on the surrounding component (Receiver == comp.Name) that need access
	// to component-local vars, and (b) funcs declared with no explicit
	// receiver but defined inside a component body (also in comp.Funcs with
	// Receiver == ""). Foreign-type methods nested inside a component body
	// (e.g. `func int.double(x int)` inside `component main`) ARE in
	// comp.Funcs too, but they don't need component scope; we check them
	// here so their return type is inferred BEFORE any top-level test func
	// (which may call them) is checked.
	// ir.BodyFuncs rather than comp.Funcs: a func an override body declared is
	// on the override and never on the live list, and checking it here resolves
	// it at package scope where the component's own vars are undefined (#230).
	owned := map[*ir.Func]bool{}
	noteOwned := func(comp *ir.Component) {
		for _, fn := range ir.BodyFuncs(comp) {
			if !fn.IsMethod() || fn.RecvName() == comp.Name {
				owned[fn] = true
			}
		}
		if added := pkg.Overlay.Overrides[comp]; added != nil {
			for _, overrides := range []map[string]ir.Override{added.Platform, added.Language} {
				for _, b := range overrides {
					for _, fn := range b.Funcs {
						if !fn.IsMethod() || fn.RecvName() == comp.Name {
							owned[fn] = true
						}
					}
				}
			}
		}
	}
	for _, comp := range pkg.Components {
		noteOwned(comp)
	}
	for _, comp := range extra {
		noteOwned(comp)
	}
	for _, fn := range pkg.Funcs {
		if owned[fn] || c.isNested(fn) || fn.IsTest {
			continue
		}
		c.checkFuncBody(fn)
	}

	c.checkComponentBodies(pkg)
	c.reportBodyComponentCollisions(pkg)
	c.reportBodyComponentCapture(pkg)
	c.reportRecursiveShapes(pkg)

	return owned
}

// finishDeclarations is what waits for every body of pkg to have been read:
// nested-func names, membership, and the purity fixed point and the rules
// judged against it.
func (c *checker) finishDeclarations(pkg *ir.Package) {
	// Every body has now been read, so no scope holds a written name any more
	// and a hoisted func can take the name it is emitted under.
	c.renameNestedFuncs(pkg)

	c.runFamilyChecks()

	// Purity + access analysis, over the checked IR with resolved symbols,
	// each function against the state its owner can reach (stateVars).
	// Every reactive var in the package, which is what a callee could reach.
	narrowVarSet := stateVars(pkg, nil)
	for _, comp := range pkg.Components {
		for _, v := range comp.Vars {
			narrowVarSet[v] = struct{}{}
		}
	}
	// A bodyless func is not analyzed: its purity is what its declaration
	// says (`const func`, a #[foreign] flag) or unknown, and an empty block
	// read as a body would call every host function pure.
	pkgVars := stateVars(pkg, nil)
	for _, fn := range pkg.Funcs {
		if hasDeclaredBody(fn) {
			analyzeEffects(c.libs.builtins, fn, pkgVars)
		}
	}
	for _, comp := range pkg.Components {
		varSet := stateVars(pkg, comp)
		for _, fn := range comp.Funcs {
			if hasDeclaredBody(fn) {
				analyzeEffects(c.libs.builtins, fn, varSet)
			}
		}
	}

	// Transitive purity propagation. analyzeEffects above only sees a
	// function's *direct* effects, so a function that merely calls an impure
	// one is left PurityPure — which the optimizer would then const-fold or
	// inline, silently discarding the transitive side effect. Propagate over
	// the call graph to a fixed point (purity only increases, so this
	// converges).
	allFuncs := make([]*ir.Func, 0, len(pkg.Funcs))
	allFuncs = append(allFuncs, pkg.Funcs...)
	for _, comp := range pkg.Components {
		allFuncs = append(allFuncs, comp.Funcs...)
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range allFuncs {
			if fn.Foreign.Name != "" {
				continue // asserted by the mark; the body is only a description
			}
			// Nor a bodyless one: an empty block calls nothing, and read as a
			// body it would lift an undeclared native from unknown to pure.
			if !hasDeclaredBody(fn) {
				continue
			}
			if raiseToCalled(fn) {
				changed = true
			}
		}
	}

	c.checkConstFuncs(allFuncs)
	c.checkComputed(pkg)
	c.checkValueFuncWrites(pkg, c.declaredFuncs(pkg))
	c.checkApplicationFuncs(pkg)
	c.checkDrawsNothing(pkg)
	c.reportImpureViewSpreads()
	c.reportImpureMatchSubjects()

	// After the fixpoint, because the rule reads what a handler writes through
	// the functions it calls and those sets are only complete now.
	c.refuseUntrackedLocals(pkg)
	c.checkUntrackedInViews(pkg)
	c.checkEffectSelfRekey(pkg)
	c.checkEffectChanges(pkg)

	// Every body is checked, so every instance is built and every type
	// parameter a call site pinned can be followed to what it pinned it to.
	c.checkRebuildKeys(pkg)

	// Same moment, same reason: a narrowing is only sound if nothing in the
	// branch could have written the value, and what a call writes is not
	// settled until the fixed point above has run.
	c.validateNarrowings(pkg, narrowVarSet)

	// Validate deferred const(expr) assertions now that function purities
	// are known.
	for _, a := range c.constAsserts {
		if !ir.IsConst(a.operand) {
			c.error(a.pos, "const() operand is not a constant expression")
		}
	}
	c.runConstArgChecks()
	c.runDefaultMatches()
	c.runConstSlotChecks()
	c.reportDeclarativeCycles(pkg)
	for _, comp := range pkg.Components {
		if comp.Const {
			c.checkConstRender(constComponentLabel(comp.Name), comp.Stmts, compDeclPos(comp))
		}
	}
}

// enterFuncBody marks the start of an imperative body -- a function, an event
// handler or a timer -- and returns the restore.
//
// It is the one place loopDepth resets. A `break` inside a lambda written in a
// loop body acts on a loop in that lambda, not on the one the lambda sits
// inside: the lambda's body runs later, or not at all, and by then the loop it
// was written in may be over.
func (c *checker) enterFuncBody() func() {
	restoreSeq := c.scopeMatchSeq()
	c.funcDepth++
	savedLoops := c.loopDepth
	c.loopDepth = 0
	restoreNarrow := c.clearNarrowings()
	// A body is a block of its own, and an expression body has none: nothing
	// in it may be bound ahead of the statement it was written in.
	restorePrelude := c.noPrelude()
	return func() {
		c.funcDepth--
		restoreSeq()
		c.loopDepth = savedLoops
		restoreNarrow()
		restorePrelude()
	}
}

func (c *checker) checkFuncBody(fn *ir.Func) {
	defer c.fileOf(funcDeclPos(fn))()
	// Deferred: the body's own call is what finds it.
	defer func() {
		if c.uninferable[fn] {
			c.error(funcDeclPos(fn), "cannot infer the return type of %q from a body that calls itself; annotate it", fn.Name)
		}
	}()
	prevFunc, prevOuter, prevNested := c.currentFunc, c.funcOuterScope, c.nestedScope
	c.currentFunc, c.funcOuterScope, c.nestedScope = fn, c.scope, nil
	defer func() {
		c.currentFunc, c.funcOuterScope, c.nestedScope = prevFunc, prevOuter, prevNested
	}()
	c.pushScope()
	defer c.popScope()
	defer c.enterFuncBody()()

	// The type parameters are in scope for the whole signature, a param's
	// default included: `v T = T{}` is the zero of what T is bound to.
	defer pushTypeParams(c, fn.RecvTypeParams, fn.TypeParams)()

	// Declare params and fill in their checked IR defaults now that scope is ready.
	astParams := map[string]ast.Param{}
	if fn.AST != nil {
		for _, ap := range fn.AST.Params.Params {
			if ap.Default != nil {
				astParams[ap.Name] = ap
			}
		}
	}
	for _, p := range fn.Params {
		c.declare(funcDeclPos(fn), p)
		if ap, ok := astParams[p.Name]; ok {
			p.Default = c.checkExprAs(ap.Default, p.Type, defaultSlot(*ap.Default.ExprPos()))
			c.refuseDefaultReadingParams(fn, p, *ap.Default.ExprPos())
			if p.Const {
				c.deferConstArg(*ap.Default.ExprPos(), p.Default, "the default of "+constParamLabel(p.Name))
			}
		}
	}

	prevReturn, prevNothing := c.returnType, c.returnsNothing
	c.returnType = fn.Return
	c.returnsNothing = fn.Return == nil && fn.AST != nil && fn.AST.Body == nil
	defer func() { c.returnType, c.returnsNothing = prevReturn, prevNothing }()

	// A method declared outside its type names its receiver as its first
	// parameter, `func Box[T].get(b Box[T])`, the brackets naming the type's
	// parameters for the body as an event override's do; one with no such
	// parameter is static. A component's event override is a method of the
	// component, and its body reads the instance as the component's does, so
	// bind `this` for one that names it. Only a written body: resolving the
	// receiver here would trip the map-key comparability check on an abstract
	// key type.
	_, onComponent := fn.RecvDecl(c.pkg).(*ir.Component)
	if onComponent && fn.AST != nil && (fn.AST.Body != nil || fn.AST.Block.IsDefined()) && fn.IsMethod() && len(fn.RecvTypeParams) > 0 &&
		!slices.ContainsFunc(fn.Params, func(p *ir.Param) bool { return p.Name == ir.ReceiverParam }) {
		// Kept on the declaration as well as in the scope: the body names it,
		// so whoever replaces the body's parameters has to know which symbol
		// the receiver is. An override reuses the declaration's where it has
		// one.
		if fn.RecvParam == nil {
			if thisType := c.resolveType(synthRecvTypeExpr(funcDeclPos(fn), fn.RecvName(), fn.RecvTypeParams)); thisType != nil {
				fn.RecvParam = &ir.Param{Name: ir.ReceiverParam, Type: thisType, Receiver: true}
			}
		}
		if fn.RecvParam != nil {
			c.declare(funcDeclPos(fn), fn.RecvParam)
		}
	}

	if fn.AST != nil && fn.AST.Body != nil {
		body := fn.AST.Body
		declared := fn.Return
		// The body is the one statement `return body`, and what it binds
		// ahead of itself goes ahead of that.
		var prelude []ir.Stmt
		restorePrelude := c.bodyPrelude(&prelude)
		bodyExpr := c.checkExprExpecting(body, declared)
		restorePrelude()
		if bodyExpr == nil {
			return
		}
		// A body is what the function returns, held to a declared return type
		// as a return statement is. One yielding nothing is a void function's.
		if declared != nil && declared.Kind != ir.TypeVoid {
			bodyExpr = c.coerce(body, bodyExpr, declared, returnSlot(*body.ExprPos()))
		}
		bodyType := exprType(bodyExpr)
		// Infer return type from expression body when there was no annotation.
		if fn.Return == nil {
			fn.Return = c.inferredType(bodyType, *body.ExprPos())
		}
		fn.Block = append(prelude, &ir.Return{AST: &ast.ReturnStmt{Pos: *body.ExprPos(), Value: body}, Value: bodyExpr})
	} else if fn.AST != nil && fn.AST.Block.IsDefined() {
		fn.Block = c.checkBlockIR(&fn.AST.Block)
		// A block-bodied func with a non-void return type must return on all
		// paths, an empty `{}` body included.
		if fn.Return != nil && fn.Return.Kind != ir.TypeVoid && fn.Return.Kind != ir.TypeInvalid &&
			!blockAlwaysReturns(fn.Block) && !lastStmtMayDiverge(fn.Block) {
			c.error(fn.AST.Pos, "missing return: %q must return %s on all paths", fn.Name, fn.Return)
		}
		// A native names an identifier that already exists, so a body written
		// beside it is emitted by nobody and read by nobody: every call is
		// routed to the foreign name instead. Both native marks tried to say
		// this themselves and could not -- a mark runs while the declaration is
		// registered, which is before any body is checked, so the block they
		// tested was always empty. Here it is not.
		if fn.Foreign.Name != "" && !fn.Foreign.Marked {
			c.error(fn.AST.Pos, "%q has a body and names %s, which already exists: the body would be emitted by nobody and read by nobody",
				fn.Name, fn.Foreign.Name)
		}
	} else if fn.AST != nil {
		// No body at all: a signature. Something else has to supply the answer,
		// and this is where that is required rather than assumed. Not of a
		// library's: a target package implements one, and its overrides are
		// attached after the library loads.
		if !c.inLibSource() && !c.bodySuppliedElsewhere(fn) {
			c.error(fn.AST.Pos, "%q has no body: give it one, or say where the answer comes from — #[intrinsic], #[foreign], or a per-target override",
				fn.Name)
		}
	}
}

// bodySuppliedElsewhere reports whether a declaration with no written body gets
// one from somewhere the checker can name.
//
// Three answers, and each is a declaration rather than a convention: an
// #[intrinsic] id every backend must implement, a #[foreign] correspondence
// whose body would only ever have described what it names, and a per-target
// override carrying the body for the target a build picks.
func (c *checker) bodySuppliedElsewhere(fn *ir.Func) bool {
	if fn == nil {
		return false
	}
	// A macro is the fourth: the declaration is where a mark's arguments and
	// documentation are written, and the compiler's implementation of that mark
	// is what runs. There has never been a body worth writing.
	// A name is what says the answer comes from outside, not a path: a
	// JavaScript global has no module to name, and #[js.native("setInterval")]
	// is the whole of what there is to say about it.
	return fn.Intrinsic != "" || fn.Foreign.Path != "" || fn.Foreign.Name != "" || c.isMacroSig(fn.Return) ||
		c.overridesOf(fn).Any()
}

// blockAlwaysReturns reports whether a statement block is guaranteed to return
// (or otherwise not fall off the end) on every path. Used for missing-return
// analysis on block-bodied funcs with a declared return type.
func blockAlwaysReturns(stmts []ir.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	return stmtAlwaysReturns(stmts[len(stmts)-1])
}

func stmtAlwaysReturns(s ir.Stmt) bool {
	switch n := s.(type) {
	case *ir.Return:
		return true
	case *ir.If:
		// An if terminates only when it has an else and both arms terminate.
		return len(n.Else) > 0 && blockAlwaysReturns(n.Body) && blockAlwaysReturns(n.Else)
	case *ir.Match:
		// A checked match takes one of its arms, so it terminates when each
		// does.
		for _, arm := range n.Arms {
			if !blockAlwaysReturns(arm.Body) {
				return false
			}
		}
		return len(n.Arms) > 0
	case *ir.For:
		// A loop with no condition never falls out of the bottom, so the only
		// way past it is a `break` -- and without one, the statement after it
		// is unreachable and the function returns from inside the loop. This
		// is what makes `for { … return … }` a complete function body, which
		// is the whole of how such a loop ends.
		breaks, continues := loopEscapes(n.Body)
		if n.Iter == nil {
			return !breaks
		}
		// Any other for terminates only when it has an else and both the body
		// (which returns before the first iteration completes) and the else
		// (empty case) terminate -- and only when no escape can carry control
		// past the pair of them. A `break` leaves the loop outright. A
		// `continue` is subtler: it ends the iteration rather than the loop,
		// so the loop can simply run out afterwards, and the else does not
		// run then either, because the body did.
		return len(n.Else) > 0 && !breaks && !continues &&
			blockAlwaysReturns(n.Body) && blockAlwaysReturns(n.Else)
	default:
		return false
	}
}

// loopEscapes reports which escapes in stmts act on the loop this block is the
// body of: whether it can `break` out, and whether it can `continue` to the
// next iteration.
//
// The two are separated because they end different things, and a caller
// reasoning about whether control can get *past* the loop cares about that. A
// break does that on its own. A continue does it only in a loop that can run
// out -- which is every loop except the one with no condition, where a
// continue is another turn of a loop that never ends by itself.
//
// A nested loop's body is not searched: an escape written there acts on that
// loop. Its else is, because the else runs when the inner body never did,
// which is after the inner loop is over and still inside this one.
func loopEscapes(stmts []ir.Stmt) (breaks, continues bool) {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.Break:
			breaks = true
		case *ir.Continue:
			continues = true
		case *ir.If, *ir.Match:
			for _, block := range ir.TransparentBlocks(n) {
				b, c := loopEscapes(*block)
				breaks, continues = breaks || b, continues || c
			}
		case *ir.For:
			b, c := loopEscapes(n.Else)
			breaks, continues = breaks || b, continues || c
		}
	}
	return breaks, continues
}

// lastStmtMayDiverge reports whether a block's final statement has control flow
// the checker does not fully model and that may not fall through: a call (which
// may raise or never return), or a build-conditional / structural container.
// Missing-return is suppressed in these cases so a function that in fact always
// diverges or returns is not wrongly rejected.
func lastStmtMayDiverge(stmts []ir.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	switch stmts[len(stmts)-1].(type) {
	case *ir.CallStmt, *ir.ErrorBoundary, *ir.SlotInst, *ir.ContextProvider, *ir.NodeInst:
		return true
	}
	return false
}

// preCheckComponentMethods runs an early pass over a component's nested
// methods (Receiver == comp.Name) to infer their return types BEFORE any
// top-level func body that may call them. The pre-pass discards its
// diagnostics — they may be spurious because component var initializers
// haven't been checked yet, so an unannotated var has no type here. The "real" check
// (with refined types and authoritative diagnostics) runs later inside
// checkComponentBody.
func (c *checker) preCheckComponentMethods(comp *ir.Component) {
	defer c.fileOf(compDeclPos(comp))()
	if comp.AST == nil {
		return
	}

	c.pushScope()
	defer c.popScope()

	prevComp := c.currentComponent
	c.currentComponent = comp
	defer func() { c.currentComponent = prevComp }()

	// Snapshot diagnostics; discard whatever the pre-pass produces, its
	// declarations included. The authoritative check runs again in
	// checkComponentBody.
	diagMark, deferred, constMark, slotMark := len(c.diags), len(c.treeChecks), len(c.constArgs), len(c.constSlotNodes)
	for p := range comp.ValueProps() {
		c.declare(compDeclPos(comp), propParam(p))
	}
	c.declareEnclosingBody(comp)
	c.declareBodyDecls(comp)
	for _, v := range comp.Vars {
		c.declare(varPos(v), v)
	}
	for _, fn := range comp.Funcs {
		// A nested func's name belongs to the body that wrote it, not to the
		// component it was hoisted onto, so it is bound by checkNestedFunc
		// alone.
		if !fn.IsMethod() && !c.isNested(fn) {
			c.declare(funcDeclPos(fn), fn)
		}
	}

	// The state's types first, from its initializers: a function checked
	// before this body -- a method written outside the component's block, a
	// test -- reads a var through a handle, and an unannotated one has no
	// type until its initializer is read.
	for _, stmt := range comp.AST.Body.Stmts {
		switch d := stmt.(type) {
		case *ast.VarDecl:
			c.checkComponentVars(d, comp)
		case *ast.ConstDecl:
			c.checkComponentConsts(d, comp)
		}
	}
	for _, fn := range comp.Funcs {
		if fn.RecvName() == comp.Name {
			c.checkFuncBody(fn)
		}
	}
	c.diags = c.diags[:diagMark]
	c.constArgs = c.constArgs[:min(constMark, len(c.constArgs))]
	c.constSlotNodes = c.constSlotNodes[:min(slotMark, len(c.constSlotNodes))]
	// The same, and here the pre-pass is followed by an authoritative one that
	// would record the check again.
	c.treeChecks = c.treeChecks[:deferred]
}

// propParam returns the Param a prop is declared as inside its component's
// body, minting it on first use. The checker walks a component's bodies more
// than once (a pre-pass for method signatures, then the authoritative pass);
// reusing one symbol keeps every Ident in every pass pointing at the same
// declaration, which is what an evaluator keyed by declaration needs.
func propParam(p *ir.Prop) *ir.Param {
	if p.Sym == nil {
		p.Sym = &ir.Param{Name: p.Name}
	}
	// Only what changed: an override is checked on a copy of a library
	// declaration whose props are the library's, which other checks and
	// builds are reading.
	if p.Sym.Type != p.Holds() {
		p.Sym.Type = p.Holds()
	}
	if p.Sym.Const != p.Const {
		p.Sym.Const = p.Const
	}
	if p.Sym.TwoWay != p.TwoWay() {
		p.Sym.TwoWay = p.TwoWay()
	}
	if p.Sym.Event != p.IsEvent() {
		p.Sym.Event = p.IsEvent()
	}
	return p.Sym
}

// bodyOwnerName names the body a declaration written mid-statement belongs to.
// A function's body wins over the component it sits in: that is the nearer
// scope, and it is the name a reader of the generated code will recognize.
func (c *checker) bodyOwnerName() string {
	switch {
	case c.currentFunc != nil && c.currentFunc.Name != "":
		return c.currentFunc.Name
	case c.currentComponent != nil:
		return c.currentComponent.Name
	}
	return ""
}

// noteBodyOwner records that owner's body declared sym, for the kinds that
// need to know: a component's own body is checked with its siblings in scope.
func (c *checker) noteBodyOwner(owner *ir.Component, sym ir.Symbol) {
	nested, isComp := sym.(*ir.Component)
	if !isComp {
		return
	}
	t := c.tables()
	if t.bodyOwner == nil {
		t.bodyOwner = map[*ir.Component]*ir.Component{}
	}
	t.bodyOwner[nested] = owner
}

// checkComponentBodies checks every component body in the package, including
// one registered mid-walk -- a range would snapshot pkg.Components' length.
func (c *checker) checkComponentBodies(pkg *ir.Package) {
	for _, comp := range pkg.Components {
		if !strings.Contains(comp.Name, ".") {
			c.ensurePropDefaults(comp)
		}
	}
	for _, f := range c.afterPropDefaults {
		f()
	}
	c.afterPropDefaults = nil
	for i := 0; i < len(pkg.Components); i++ {
		// A dotted name is an extension declaration, `component sngl.X`:
		// mergePlatformExtensions splices its blocks into the component it
		// names and checkPendingExtensions checks them there.
		if strings.Contains(pkg.Components[i].Name, ".") {
			continue
		}
		c.checkBodyOnce(pkg.Components[i])
	}
}

// checkPropDefaults checks comp's prop defaults against what each prop takes
// under declBindings, and gives an unannotated prop the type of its default.
func (c *checker) checkPropDefaults(comp *ir.Component, declBindings map[string]*ir.Type) {
	if c.propDefaultsChecked == nil {
		c.propDefaultsChecked = map[*ir.Component]bool{}
	}
	c.propDefaultsChecked[comp] = true
	// param entry we declare below picks up the inferred type.
	if comp.AST != nil {
		// Matched by name: an override's copy holds only the props its list
		// selected, and a slot is a Param too without being a prop.
		byName := make(map[string]*ir.Prop, len(comp.Props))
		for p := range comp.ValueProps() {
			byName[p.Name] = p
		}
		for _, pd := range comp.AST.Props.Props {
			if !pd.IsSlot() {
				// A default is the declaration's, written in its file against
				// its imports. An override installed on the declaration has
				// no business reading it again from the override's file, where
				// `task Task = Task.none` names a type nothing there imports;
				// once the declaration's own check has set it, it stands.
				prop := byName[pd.Name]
				if prop != nil && pd.Default != nil && !(c.installedOverride == comp && prop.Default != nil) {
					// A default states a value of what the prop takes here,
					// which for `on T = 0` under `<T = int>` is an int. A
					// parameter with no default of its own leaves the prop type
					// standing, and then the declaration says nothing the
					// default could disagree with.
					want := prop.Holds().Substitute(declBindings)
					// `T{}` is the zero of whatever T is bound to, the default
					// T's own default makes it here included.
					s := defaultSlot(comp.AST.Pos)
					s.accept = func(val ir.Expr, _ *ir.Type) bool { return typeParamZero(val) }
					prop.Default = c.checkExprAs(pd.Default, want, s)
					if prop.Const {
						c.deferConstArg(*pd.Default.ExprPos(), prop.Default, "the default of "+constPropLabel(prop.Name, comp))
					}
					// A family's default is what every member omitting the
					// prop holds, and no call site sets it.
					if comp.IsFamily() {
						c.deferConstArg(*pd.Default.ExprPos(), prop.Default, fmt.Sprintf("the default of %s's prop %q", comp.Name, prop.Name))
						c.inheritDefault(prop)
					}
					initType := exprType(prop.Default)
					if pd.Type == nil && initType.Kind != ir.TypeInvalid && initType.Kind != ir.TypeVoid {
						prop.Type = c.inferredType(initType, *pd.Default.ExprPos())
					}
				}
			}
		}
	}
}

// ensurePropDefaults types comp's unannotated props from their defaults
// before any body is checked, in the scope comp's own body check gives them.
// A prop typed by its default is typed: a call site gives it what it gives an
// annotated one, a struct literal its type included, wherever the component
// is declared -- `box(style={fontWeight=bold})` above `component box(style =
// ui.Style{})` read `bold` as a name of its own.
func (c *checker) ensurePropDefaults(comp *ir.Component) {
	if c.propDefaultsChecked[comp] || comp.AST == nil || !hasUntypedDefault(comp.AST) {
		return
	}
	defer c.fileOf(c.bodyFilePos(comp))()
	c.scope = ir.NewScope(c.scope)
	defer c.popScope()
	prevComp, prevScope := c.currentComponent, c.componentScope
	c.currentComponent, c.componentScope = comp, c.scope
	defer func() { c.currentComponent, c.componentScope = prevComp, prevScope }()
	c.declareEnclosingBody(comp)
	if len(comp.TypeParams) > 0 {
		defer pushTypeParams(c, comp.TypeParams)()
	}
	c.checkPropDefaults(comp, declTypeBindings(comp))
}

// hasUntypedDefault reports whether a component declares a prop whose type
// only its default gives.
func hasUntypedDefault(comp *ast.ComponentDecl) bool {
	for _, pd := range comp.Props.Props {
		if !pd.IsSlot() && pd.Type == nil && pd.Default != nil {
			return true
		}
	}
	return false
}

// checkBodyOnce checks comp's body, and the body that declared it first: an
// unannotated `var` gets its type from the owner's own body check, and pass1
// registers a nested declaration ahead of its owner.
func (c *checker) checkBodyOnce(comp *ir.Component) {
	if c.bodyChecked[comp] {
		return
	}
	if c.bodyChecked == nil {
		c.bodyChecked = map[*ir.Component]bool{}
	}
	c.bodyChecked[comp] = true
	if owner := c.bodyOwnerOf(comp); owner != nil {
		c.checkBodyOnce(owner)
	}
	c.checkComponentBody(comp)
	c.checkLateOverrides(comp)
}

// checkLateOverrides checks the program's overrides of comp that waited on
// comp's own body.
func (c *checker) checkLateOverrides(comp *ir.Component) {
	late := c.lateOverrides[comp]
	if len(late) == 0 {
		return
	}
	delete(c.lateOverrides, comp)
	saved := c.scope
	defer func() { c.scope = saved }()
	defer c.saveFile()()
	for _, pe := range late {
		c.checkOverride(pe, nil)
	}
}

// checkOverrideNestedBodies checks the bodies of the components an override
// body declared, and records them as checked so pass2 does not check them
// again against the base declaration, which never holds the override. checkBodyOnce's owner-first
// ordering from the other end: the caller has checked the owner already,
// because pass2 never reaches an override body.
func (c *checker) checkOverrideNestedBodies(decls []ir.Symbol) {
	for _, sym := range decls {
		nested, ok := sym.(*ir.Component)
		if !ok || c.bodyChecked[nested] {
			continue
		}
		if c.bodyChecked == nil {
			c.bodyChecked = map[*ir.Component]bool{}
		}
		c.bodyChecked[nested] = true
		c.checkComponentBody(nested)
		c.checkOverrideNestedBodies(nested.BodyDecls)
	}
}

// declareBodyDecls rebinds what comp's body declares: a scope cannot span the
// two passes, so pass2 declares them again from the symbols.
func (c *checker) declareBodyDecls(comp *ir.Component) {
	// The symbols were declared, and a duplicate among them reported, when
	// pass1 collected the body; this binds them again for every body read in
	// that scope, and reporting again said it once a read.
	c.quietly(func() {
		for _, sym := range comp.BodyDecls {
			c.declare(declPos(sym), sym)
		}
	})
}

// declareEnclosingBody declares, into comp's body scope, what the body comp
// was written in declares -- body decls, props, vars and receiverless funcs,
// outermost owner first so a nearer declaration shadows a farther one. No-op
// for a component nobody's body declared.
//
// A method is not among them: it has a receiver rather than a name in scope,
// and lookupBodyMethod is what walks the chain for one.
func (c *checker) declareEnclosingBody(comp *ir.Component) {
	owner := c.bodyOwnerOf(comp)
	if owner == nil {
		return
	}
	c.declareEnclosingBody(owner)
	c.declareBodyDecls(owner)
	for p := range owner.ValueProps() {
		c.declare(compDeclPos(owner), propParam(p))
	}
	for _, v := range owner.Vars {
		c.declare(varPos(v), v)
	}
	for _, fn := range owner.Funcs {
		if !fn.IsMethod() && !c.isNested(fn) {
			c.declare(funcDeclPos(fn), fn)
		}
	}
}

func (c *checker) checkComponentBody(comp *ir.Component) {
	defer c.fileOf(c.bodyFilePos(comp))()
	c.scope = ir.NewScopeSize(c.scope, len(comp.Props)+len(comp.Vars)+len(comp.Funcs))
	defer c.popScope()

	prevComp, prevScope := c.currentComponent, c.componentScope
	c.currentComponent, c.componentScope = comp, c.scope
	defer func() { c.currentComponent, c.componentScope = prevComp, prevScope }()

	// A body-local component sees the body it was written in: its sibling
	// declarations, and its props, vars and funcs (#202).
	c.declareEnclosingBody(comp)

	// The body may name the component's type parameters, and a prop default is
	// checked against what they stand for here. A call site binds them from the
	// props it supplies; a declaration has only the parameters' own defaults,
	// which is what declTypeBindings collects.
	//
	// The claim holds for what this pass reads. It did not hold for a state
	// declaration, whose annotation is resolved back in pass1 by
	// collectComponentDecls -- outside this scope, and until that pass pushed
	// one of its own, `var last T` was "unknown type" in the body of the
	// declaration that introduces T.
	if len(comp.TypeParams) > 0 {
		defer pushTypeParams(c, comp.TypeParams)()
	}
	declBindings := declTypeBindings(comp)

	// Check prop defaults first (before declaring props as params in scope) so
	// that an unannotated prop's type can be inferred from its default and the
	// param entry we declare below picks up the inferred type. A component a
	// call site above it names had them checked ahead (ensurePropDefaults).
	if !c.propDefaultsChecked[comp] {
		c.checkPropDefaults(comp, declBindings)
	}

	// Declare props as params now that any default-driven type inference has
	// finalized prop.Type.
	for p := range comp.ValueProps() {
		c.declare(compDeclPos(comp), propParam(p))
	}

	c.declareBodyDecls(comp)

	for _, v := range comp.Vars {
		c.declare(varPos(v), v)
	}
	for _, fn := range comp.Funcs {
		if !fn.IsMethod() {
			if c.isNested(fn) {
				continue
			}
			c.declare(funcDeclPos(fn), fn)
		} else {
			// Type-attached method registered on the symbol table so method
			// lookup at call sites finds it. Nested funcs on this component
			// (desugared with Receiver = comp.Name) are *not* declared in
			// scope by bare name; component-body references resolve through
			// the currentComponent-aware path in inferIdent / inferCall.
			if prev := c.declareMethod(compDeclPos(comp), fn); prev != nil {
				c.reportDuplicateMethod(compDeclPos(comp), fn, prev, "component "+fn.RecvName())
			}
		}
	}

	// Declare named-node ids as component-scoped bindings so a bare reference
	// to a `#id`-tagged node resolves (this is also what lets lowered IR,
	// whose synthesized node handles are referenced by bare name, round-trip
	// through reparse + recheck). Node handles are typed by their component and immutable.
	if comp.AST != nil {
		c.declareNodeIDs(&comp.AST.Body)
	}

	// Check var/const initializers first so types are inferred before function bodies.
	if comp.AST != nil && comp.AST.Body.IsDefined() {
		for _, stmt := range comp.AST.Body.Stmts {
			switch s := stmt.(type) {
			case *ast.ConstDecl:
				c.checkComponentConsts(s, comp)
			case *ast.VarDecl:
				c.checkComponentVars(s, comp)
			}
		}
		// With the vars typed, so a prop reading one binds.
		for _, stmt := range comp.AST.Body.Stmts {
			c.preSpecializeHandles(stmt, true)
		}
	}

	// Check nested function bodies (vars are now fully typed). Component
	// nested methods (Receiver = comp.Name) were already pre-checked once
	// in pass2 with provisional var types; running them again here with
	// fully-typed vars produces the authoritative diagnostics. Reset
	// fn.Return so the pre-pass's provisional inference doesn't shadow
	// the authoritative one.
	for _, fn := range comp.Funcs {
		// Foreign-type methods nested inside a component body (e.g.
		// `func int.double` inside `component main`) don't need component
		// scope and are checked by pass2's pkg.Funcs loop.
		if fn.IsMethod() && fn.RecvName() != comp.Name {
			continue
		}
		if c.isNested(fn) {
			continue
		}
		if fn.RecvName() == comp.Name && fn.AST != nil && fn.AST.ReturnType == nil {
			fn.Return = nil
		}
		c.checkFuncBody(fn)
	}

	if comp.AST != nil && comp.AST.Body.IsDefined() {
		for _, stmt := range comp.AST.Body.Stmts {
			switch stmt.(type) {
			case *ast.ConstDecl, *ast.VarDecl:
				continue // already checked above
			case *ast.FuncDef:
				continue // already checked above
			case *ast.StructDef, *ast.EnumDef, *ast.UnitDef, *ast.ComponentDecl:
				continue // registered in pass1, rebound above
			default:
				if s := c.checkStmt(stmt); s != nil {
					comp.Stmts = append(comp.Stmts, s)
				}
			}
		}
		c.checkSlotInsertions(comp)
	}

	c.checkHostClass(comp)
	c.checkKtOverrides(comp)

	body := comp.Stmts
	c.deferFamilyCheck(func() { c.checkFamilyParamBody(comp, body) })
	// What a body puts in the tree is held to the family the component is a
	// member of, which is the one position nothing else asks about: the other
	// five are a container asking about its children. A tree-less component
	// has a nil Tree and falls out of checkTreeMembership, which is what keeps
	// it to checkTreelessBody's rule alone rather than reporting it twice.
	at := compDeclPos(comp)
	c.deferFamilyCheck(func() {
		c.checkFamilyMembership(comp, at, body, comp.Family.In(c.pkg), "in the body of "+comp.Name)
	})
}

// declareNodeIDs declares every named visual node's #id within block as a
// component/window-scoped binding, so a bare reference to a `#id`-tagged node
// resolves. Node handles are typed by their component and immutable; this is also the
// mechanism that lets lowered IR — whose synthesized node handles (`__nN`,
// `__root`) are referenced by bare name — round-trip through reparse + check.
func (c *checker) declareNodeIDs(block *ast.StmtBlock) {
	c.declareNodeIDsIn(block, nil)
}

// nodeCount is what one scope says about a handle reached through it from
// outside. An `if` may not have run, so the handle is an `option`; a `for` may
// have run any number of times, so it is a `list`. A for-else is the first and
// not the second: it runs at most once, when the loop did not run at all.
type nodeCount int

const (
	countOption nodeCount = iota
	countList
)

// scopeNoun names what a count crossed, and scopeAdvice says what to do about
// it -- for the diagnostic reportCountedHandleRead writes at the read.
func (k nodeCount) scopeNoun() string {
	switch k {
	case countList:
		return "a for"
	default:
		return "an if"
	}
}

func (k nodeCount) scopeAdvice() string {
	switch k {
	case countList:
		return "read it inside the loop"
	default:
		return "read it inside the if"
	}
}

// withCount is counts plus one, copied rather than appended in place. The walk
// below is depth-first and hands the result to a callee that appends to it
// again, so sharing a backing array would let a deeper level overwrite the
// count a shallower one is still holding.
func withCount(counts []nodeCount, k nodeCount) []nodeCount {
	out := make([]nodeCount, len(counts)+1)
	copy(out, counts)
	out[len(counts)] = k
	return out
}

// declareNodeIDsIn hoists the node ids in block. counts is the chain of scopes
// crossed to reach it, outermost first, and is what the handle's type is
// counted by: a node written inside a `for` inside an `if` reads from outside
// both as `list[T]`.
//
// Each block's own ids are hoisted again, at their own depth, into the scope
// checkBlockIR pushes for it — so a read from *inside* the scope is the plain
// handle it has always been, shadowing the wrapped binding this leaves
// outside.
func (c *checker) declareNodeIDsIn(block *ast.StmtBlock, counts []nodeCount) {
	if block == nil || !block.IsDefined() {
		return
	}
	for _, s := range block.Stmts {
		c.declareNodeIDsStmt(s, counts)
	}
}

// declareOwnNodeIDs hoists only the ids at this block's own depth: it reaches
// through a node's children, which are the same scope, and stops at an `if` or
// a `for`, which are not. The block each of those opens hoists its own when
// checkBlockIR reaches it, so descending here would claim the name twice --
// and claim it *before* the block's own statements are checked, which is what
// made a `#label` inside an `if` collide with a sibling `var label` that
// previously won the name outright.
// headNames are the names the enclosing construct's own head binds -- a loop's
// variables. They are declared in the scope the head pushed, one out from the
// body, so a LookupLocal here would miss them; and they are what the body was
// written against, so `for var item = items { text #item(value=item) }` must
// keep reading the element. An id is the thing that gives way, as it does to a
// sibling declaration.
func (c *checker) declareOwnNodeIDs(block *ast.StmtBlock, headNames ...string) {
	if block == nil || !block.IsDefined() {
		return
	}
	heads := map[string]bool{}
	for _, n := range headNames {
		if n != "" {
			heads[n] = true
		}
	}
	c.declareOwnNodeIDsIn(block, heads, blockDeclaredNames(block))
}

// declareOwnNodeIDsIn re-binds each id in block's scope, where it reads as
// the plain handle rather than the counted one the component scope holds. A
// head, and a name the block itself declares, are closer than the component
// scope the id belongs to, and shadow it there as they would any outer name.
func (c *checker) declareOwnNodeIDsIn(block *ast.StmtBlock, heads, declared map[string]bool) {
	if block == nil || !block.IsDefined() {
		return
	}
	for _, s := range block.Stmts {
		switch n := s.(type) {
		case *ast.VisualNode:
			target := visualNodeTarget(n)
			if !heads[n.ID] && !declared[n.ID] {
				c.declareNodeID(n.ID, target, n.Pos, nil)
			}
			// Through a canvas as through anything else. Stopping at a family
			// change here while declareNodeIDsStmt no longer does left an id
			// written in a canvas inside an `if` hoisted with the `if`'s count
			// at the outer scope and never re-declared in the `if`'s own -- so
			// a read from inside that same `if` was told to "read it inside
			// the if", which is where it already was.
			c.declareOwnNodeIDsIn(&n.Block, heads, declared)
		case *ast.CallStmt:
			if target, id, isElem := elementRefCallInfo(n.Call); isElem && !heads[id] && !declared[id] {
				c.declareNodeID(id, target, n.Pos, nil)
			}
		}
	}
}

// blockDeclaredNames is the names this block's own statements declare, read
// before they are checked: the re-binding runs first, so measuring the scope
// would find nothing there yet.
func blockDeclaredNames(block *ast.StmtBlock) map[string]bool {
	if block == nil || !block.IsDefined() {
		return nil
	}
	var out map[string]bool
	add := func(name string) {
		if name == "" {
			return
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[name] = true
	}
	specs := func(ss []ast.VarSpec) {
		for _, sp := range ss {
			for _, n := range sp.Names {
				add(n)
			}
		}
	}
	for _, s := range block.Stmts {
		switch n := s.(type) {
		case *ast.VarDecl:
			specs(n.Specs)
		case *ast.ConstDecl:
			specs(n.Specs)
		case *ast.FuncDef:
			add(n.Name)
		case *ast.StructDef:
			add(n.Name)
		case *ast.EnumDef:
			add(n.Name)
		case *ast.UnitDef:
			add(n.Name)
		case *ast.ComponentDecl:
			add(n.Name)
		}
	}
	return out
}

func (c *checker) declareNodeIDsStmt(s ast.Stmt, counts []nodeCount) {
	switch n := s.(type) {
	case *ast.VisualNode:
		c.declareNodeID(n.ID, visualNodeTarget(n), n.Pos, counts)
		// What a node's block renders hoists at the node's own count, whatever
		// family it is: a window's body as a vbox's. A canvas used to stop the
		// hoist outright, because a shape is spliced into the calls that paint
		// it before any backend sees one and a typed `dot.r` therefore rendered
		// nothing -- but refusing the id was restating that silence rather than
		// answering it. passNodePropReads answers it: a prop read off a node the
		// target keeps nothing of is the expression the prop was given, and
		// which nodes those are is what a primitive says with
		// `#[gen.renders(identity)]`.
		c.declareNodeIDsIn(&n.Block, counts)
	case *ast.CallStmt:
		// `text #out(...)` / `button(@click)` parse as call statements but
		// carry an element-ref id semantically.
		if target, id, isElem := elementRefCallInfo(n.Call); isElem {
			c.declareNodeID(id, target, n.Pos, counts)
		}
	case *ast.IfStmt:
		c.declareNodeIDsIn(&n.Body, withCount(counts, countOption))
		c.declareNodeIDsIn(&n.Else, withCount(counts, countOption))
	case *ast.MatchStmt:
		// A match is an if chain: each arm renders where it is taken.
		for _, arm := range n.Arms {
			c.declareNodeIDsIn(&arm.Body, withCount(counts, countOption))
		}
	case *ast.ForStmt:
		c.declareNodeIDsIn(&n.Body, withCount(counts, countList))
		c.declareNodeIDsIn(&n.Else, withCount(counts, countOption))
	}
}

// declareNodeID binds one node id, as any declaration binds its name: hoisted
// to the scope of the component (or window) it is written in, where it
// shadows whatever an enclosing scope bound -- a package's `component card`
// beside `card #card`, a package func beside `button #bump`. target names the
// component the node instantiates.
//
// Another declaration of the name in that same scope -- a var, a prop, a
// method -- is a redeclaration. The same id written again is the one handle,
// which each spliced copy shares (see design/nodes.md).
func (c *checker) declareNodeID(id, target string, pos ast.Pos, counts []nodeCount) {
	if id == "" {
		return
	}
	if sym, ok := c.scope.LookupLocal(id); ok {
		if v, isVar := sym.(*ir.Var); !isVar || !v.NodeHandle {
			c.reportNodeIDRedeclared(id, pos, declPos(sym))
		}
		return
	}
	// A component's methods are registered under the component as receiver,
	// not in scope by bare name, so the scope does not see them.
	if c.currentComponent != nil {
		if fn, ok := c.lookupBodyMethod(id); ok {
			c.reportNodeIDRedeclared(id, pos, funcDeclPos(fn))
			return
		}
	}
	typ := c.countedHandleType(c.nodeHandleType(target), counts)
	v := &ir.Var{Name: id, Type: typ, IsConst: true, NodeHandle: true}
	if len(counts) > 0 {
		// The outermost count is what a reader out here crossed first, and so
		// what the diagnostic names. Kept beside the var rather than on it:
		// nothing but the message reads it, and ir.Var already carries three
		// fields for the sake of one node kind.
		if c.handleCount == nil {
			c.handleCount = map[*ir.Var]nodeCount{}
		}
		c.handleCount[v] = counts[0]
	}
	c.declare(pos, v)
}

func (c *checker) reportNodeIDRedeclared(id string, pos, prev ast.Pos) {
	if prev.Line > 0 {
		c.error(pos, "%q redeclared in this component (previous declaration at %s)", id, prev)
		return
	}
	c.error(pos, "%q redeclared in this component", id)
}

// nodeHandleType is what a handle to a rendered instance of target reads at --
// the same answer elementRef reaches for `c.<id>`, arrived at
// directly because the hoisting pass already has the name.
func (c *checker) nodeHandleType(target string) *ir.Type {
	if comp := c.componentNamed(target); comp != nil {
		if t := comp.SymType(); t != nil {
			return t
		}
	}
	return TypInvalid
}

// countedHandleType is a handle as read from outside the scopes it was reached
// through, by the rule a `c.<id>` read follows (elementRef): a list if any of
// them repeats, an option if any is conditional.
func (c *checker) countedHandleType(typ *ir.Type, counts []nodeCount) *ir.Type {
	k := ir.RefOne
	for _, count := range counts {
		switch count {
		case countOption:
			k = k.Inside(ir.RefOption)
		case countList:
			k = k.Inside(ir.RefList)
		}
	}
	return k.Wrap(typ, c.listOf)
}

// componentNamed resolves a visual node's target, bare or `pkg.Name`.
func (c *checker) componentNamed(target string) *ir.Component {
	if target == "" {
		return nil
	}
	pkg, name, qualified := strings.Cut(target, ".")
	if !qualified {
		// A node position names a component, past an id of the same name.
		if sym, ok := c.scope.LookupComponent(target); ok {
			comp, _ := sym.(*ir.Component)
			return comp
		}
		return nil
	}
	sym, ok := c.scope.Lookup(pkg)
	if !ok {
		return nil
	}
	ns, ok := sym.(*ir.Namespace)
	if !ok || ns.Pkg == nil {
		return nil
	}
	member, ok := ns.Pkg.Symbols.LookupMember(name)
	if !ok {
		// `html.button` is the package's wildcard element, whose handle is
		// one as much as a declared component's is. An ambiguity is the
		// node's to report.
		matches := nsScope(ns).WildcardMatches(name)
		if len(matches) != 1 {
			return nil
		}
		member = matches[0]
	}
	comp, _ := member.(*ir.Component)
	return comp
}

// validateStringDomainLiteral checks whether a string literal is valid for a
// special type like color, date, email, etc.
func (c *checker) validateStringDomainLiteral(pos ast.Pos, typ *ir.Type, initExpr ir.Expr) {
	lit, ok := initExpr.(*ir.Literal)
	if !ok || lit.Type.Kind != ir.TypeString {
		return
	}
	val := lit.Value

	// A color is never a string; the token `#…` is validated where it is built,
	// in lowerHexLiteral.
	switch {
	case ir.IsDateStruct(typ):
		if !regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`).MatchString(val) {
			c.error(pos, "invalid date literal %q", val)
		}
		return
	case ir.IsTimeStruct(typ):
		if !regexp.MustCompile(`^\d{2}:\d{2}(:\d{2})?$`).MatchString(val) {
			c.error(pos, "invalid time literal %q", val)
		}
		return
	case ir.IsDateTimeStruct(typ):
		if !regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}`).MatchString(val) {
			c.error(pos, "invalid datetime literal %q", val)
		}
		return
	}
}

// flattenDotImport lifts an imported package's exported declarations into the
// current scope, so `import . "p"` makes them available unqualified — the same
// shape loadStdlib gives the stdlib, reached by an explicit import instead.
//
// Imports are processed first in pass1, so anything the user declares afterwards
// lands in the same scope and overwrites the dot-imported binding of that name.
// That is what preserves override semantics: a user declaration shadows a
// dot-imported one exactly as it shadows a lifted stdlib one.
//
// Unexported names are skipped, matching qualified access (see rejectUnexported).
//
// Two dot imports lifting the same name is an error. Silently taking the last
// one would make which package a bare name refers to depend on import order.
func (c *checker) flattenDotImport(imp *ast.Import, irImport *ir.Import) {
	if irImport.Pkg == nil {
		// Macro-only or unresolved package — nothing to lift. Not an error: the
		// import may exist purely to enable a macro.
		return
	}
	pkg := irImport.Pkg
	c.markForeign(pkg)
	dst := c.importScope()
	claim := func(name string) bool {
		return c.claimTopLevel(name, imp.Pos, bindDot, imp.Path)
	}
	// Methods need no lifting: they live on the receiver's declaration, so
	// lifting the type lifts its members with it.
	// Sorted, so two dot imports colliding on several names report the same
	// one every time.
	for _, name := range slices.Sorted(maps.Keys(pkg.Symbols.Root.Symbols)) {
		sym := pkg.Symbols.Root.Symbols[name]
		if !exported(sym) {
			continue
		}
		// Don't re-bind a namespace the imported package itself imported; dot
		// import lifts the package's own declarations, not its import graph.
		// The stdlib is the exception: `i18n`, `html` and `lower` are
		// namespaces it declares as part of its own surface.
		if _, isNS := sym.(*ir.Namespace); isNS {
			if pkg != c.stdlibPkg {
				continue
			}
			// Deliberately unclaimed. A lifted namespace names a package, and
			// a file may name that same package itself — `import
			// "sngl:internal/lower"` alongside the stdlib that already exposes
			// it. Both bindings mean the same package, so this is a restated
			// name rather than an ambiguous one. Only the stdlib lifts
			// namespaces, so no second dot import can disagree about one.
			c.bindLifted(imp.Pos, dst, sym)
			continue
		}
		if !claim(sym.SymName()) {
			continue
		}
		c.bindLifted(imp.Pos, dst, sym)
	}
}

// finishRestSlot derives the children contract from the rest slot. A component
// without one has no contract, which is what refuses children at every call
// site.
func (c *checker) finishRestSlot(comp *ir.Component) {
	if slot := comp.RestSlot(); slot != nil {
		comp.ChildrenType = c.childrenTypeFor(slot)
	}
}

// nodeHandleSym is the binding declareNodeID made for a written `#id`, or nil
// when the id is empty or the name was already taken by a prop, var or method
// (declareNodeID declines to shadow one).
func (c *checker) nodeHandleSym(id string) *ir.Var {
	if id == "" {
		return nil
	}
	sym, ok := c.scope.Lookup(id)
	if !ok {
		return nil
	}
	v, ok := sym.(*ir.Var)
	if !ok || !v.NodeHandle {
		return nil
	}
	return v
}

// familiesFirst orders a package's component declarations so each is
// registered after the ones in this package its return position and slot types
// name, and otherwise in source order.
//
// A family is a component, so the declarations naming it -- its members in
// their return position, its hosts in a slot -- need it registered first: a
// component is bound only once its own signature has resolved, and a name
// resolving to nothing is an error rather than a forward reference. Structs
// have shells for the same reason. What the order gives is `sngl:build`'s
// `family` ahead of the families naming it and a family ahead of its members,
// whichever order the files were written in. A cycle is left in source order,
// where the name that closes it reports itself as unresolved.
func familiesFirst[T any](pending []T, decl func(T) *ast.ComponentDecl) []int {
	byName := make(map[string]int, len(pending))
	for i, p := range pending {
		byName[decl(p).Name] = i
	}
	deps := func(d *ast.ComponentDecl) []int {
		var out []int
		note := func(t ast.TypeExpr) {
			if nt, ok := t.(*ast.NamedType); ok && nt.Package == "" {
				if j, ok := byName[nt.Name]; ok {
					out = append(out, j)
				}
			}
		}
		note(d.ChildrenType)
		for _, pd := range d.Props.Props {
			if ct, _, isSlot := ast.SlotType(pd.Type); isSlot && ct != nil {
				note(ct.Tree)
				if nt, ok := ct.Tree.(*ast.NamedType); ok {
					for _, arg := range nt.TypeArgs {
						note(arg)
					}
				}
			}
		}
		return out
	}
	order := make([]int, 0, len(pending))
	state := make([]uint8, len(pending)) // 0 unvisited, 1 visiting, 2 done
	var visit func(i int)
	visit = func(i int) {
		if state[i] != 0 {
			return
		}
		state[i] = 1
		for _, j := range deps(decl(pending[i])) {
			visit(j)
		}
		state[i] = 2
		order = append(order, i)
	}
	for i := range pending {
		visit(i)
	}
	return order
}

// declTables is what the checker records about declarations beside the IR,
// kept by whoever owns the declaration: a library load's on its libCache,
// where a check that finds the library loaded reads them, and a program's on
// its checker.
type declTables struct {
	// typeParamSyms holds one symbol per declared type parameter, by where it
	// is written, so every push of a declaration's parameters binds the same
	// one (typeParamSym).
	typeParamSyms map[typeParamKey]*ir.TypeParamSym
	// bodyOwner is the body a body-local component was declared in, so its own
	// body can be checked with its siblings in scope.
	bodyOwner map[*ir.Component]*ir.Component
	// anonStructs interns one synthesized declaration per package and
	// canonical anonymous struct signature; see internAnonStruct. anonNames
	// is the names already taken in each, since two signatures can spell one.
	anonStructs map[*ir.Package]map[string]*ir.StructDef
	anonNames   map[*ir.Package]map[string]bool
	anonUnits   map[*ast.UnitDef]*ir.UnitDef
	// nested is the funcs written inside another function body and hoisted
	// out of it (checkNestedFunc). A func at the root of a window body is
	// hoisted too and is not one: it is the window's own. Which is which is
	// only the checker's question -- a hoisted func is an ordinary member of
	// what it joined -- so it is asked here rather than of the IR.
	nested map[*ir.Func]bool
	// inheritedProps are the props a member took from its family's default
	// rather than declaring, each mapped to the family's prop.
	inheritedProps map[*ir.Prop]*ir.Prop
}

// tables is where a record about a declaration being registered goes: the
// library's while a library package loads, the program's otherwise.
func (c *checker) tables() *declTables {
	if c.libLoadPkg != nil {
		return &c.libs.decls
	}
	return &c.decls
}

// bodyOwnerOf is the body comp was declared in, or nil.
func (c *checker) bodyOwnerOf(comp *ir.Component) *ir.Component {
	if owner := c.decls.bodyOwner[comp]; owner != nil {
		return owner
	}
	return c.libs.decls.bodyOwner[comp]
}

// isNested reports whether fn was written inside another function body.
func (c *checker) isNested(fn *ir.Func) bool {
	return c.decls.nested[fn] || c.libs.decls.nested[fn]
}

// inheritedFrom is the family prop p was inherited from, or nil.
func (c *checker) inheritedFrom(p *ir.Prop) *ir.Prop {
	if fp := c.decls.inheritedProps[p]; fp != nil {
		return fp
	}
	return c.libs.decls.inheritedProps[p]
}

// refuseDefaultReadingParams reports a parameter's default that names one of
// its function's parameters. A default is evaluated where the call is
// written, as a component prop's is, and no parameter is in scope there.
func (c *checker) refuseDefaultReadingParams(fn *ir.Func, p *ir.Param, pos ast.Pos) {
	_ = ir.Walk(p.Default, func(n ir.Node) error {
		id, ok := n.(*ir.Ident)
		if !ok {
			return nil
		}
		if q, ok := id.Sym.In(c.pkg).(*ir.Param); ok && (q == fn.RecvParam || slices.Contains(fn.Params, q)) {
			at := pos
			if id.AST != nil {
				at = id.AST.Pos
			}
			c.error(at, "the default of %q reads parameter %q: a default is evaluated at the call, where no parameter is in scope", p.Name, q.Name)
			return ir.SkipDir
		}
		return nil
	})
}

// reportHandleCallDefaults reports a call of a component's method through a
// handle that leaves out an argument whose default reads the component: its
// state, its props, its methods or the nodes it names. A default is written
// where the call is, and a call outside the component reaches none of those.
func (c *checker) reportHandleCallDefaults() {
	visit := func(n ir.Node) error {
		call, ok := n.(*ir.Call)
		if !ok || call.Func.In(c.pkg) == nil || !call.Func.In(c.pkg).OnComponent() || len(call.Func.In(c.pkg).Params) == 0 || !call.Func.In(c.pkg).Params[0].Receiver {
			return nil
		}
		if len(call.Args) == 0 || call.Args[0].Name != "" {
			return nil
		}
		comp := call.Func.In(c.pkg).RecvDecl(c.pkg).(*ir.Component)
		if isOwnReceiver(call.Args[0].Value, comp) {
			return nil
		}
		given := map[string]bool{}
		for _, a := range call.Args[1:] {
			given[a.Name] = true
		}
		for _, p := range call.Func.In(c.pkg).Params[1:] {
			if given[p.Name] || p.Default == nil {
				continue
			}
			if what := readsComponent(p.Default, comp); what != "" && call.AST != nil {
				c.error(call.AST.Pos, "the default of %q reads %s of %s, which a call through a handle cannot reach: pass %s", p.Name, what, comp.Name, p.Name)
			}
		}
		return nil
	}
	_ = ir.Walk(c.pkg, visit)
	for _, body := range c.overrideBodies() {
		_ = ir.Walk(body, visit)
	}
}

// overrideBodies is every override body the program wrote, which no walk of
// the package reaches: those of its own declarations, and those it holds in
// its overlay.
func (c *checker) overrideBodies() []any {
	var out []any
	add := func(ovs *ir.Overrides, mine func(ir.Override) bool) {
		for _, kind := range []ir.BuiltinKind{ir.BuiltinFamilyPlatform, ir.BuiltinFamilyLanguage} {
			for _, ov := range *ovs.Of(kind) {
				if !mine(ov) {
					continue
				}
				out = append(out, &ir.Component{Body: ov.Body})
			}
		}
	}
	all := func(ir.Override) bool { return true }
	for _, comp := range c.pkg.Components {
		add(ir.OverridesOf(comp), all)
	}
	for _, fn := range c.pkg.Funcs {
		add(ir.OverridesOf(fn), all)
	}
	for _, ovs := range c.pkg.Overlay.Overrides {
		add(ovs, func(ov ir.Override) bool { return ov.Pkg == c.declPkg() })
	}
	return out
}

// readsComponent names what of comp e reads -- one of its vars, props,
// methods or node handles -- or is empty.
func readsComponent(e ir.Expr, comp *ir.Component) string {
	handles := map[*ir.Var]bool{}
	_ = ir.Walk(comp.Stmts, func(n ir.Node) error {
		if ni, ok := n.(*ir.NodeInst); ok && ni.Handle != nil {
			handles[ni.Handle] = true
		}
		return nil
	})
	var what string
	_ = ir.Walk(e, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			switch s := x.Sym.Raw.(type) {
			case *ir.Var:
				if slices.Contains(comp.Vars, s) || handles[s] {
					what = fmt.Sprintf("%q", x.Name)
				}
			case *ir.Param:
				if slices.ContainsFunc(comp.Props, func(p *ir.Prop) bool { return p.Sym == s }) {
					what = fmt.Sprintf("%q", x.Name)
				}
			}
		case *ir.Call:
			if x.Func.Raw != nil && x.Func.Raw.RecvDecl(nil) == ir.Symbol(comp) {
				what = fmt.Sprintf("%q", x.Func.Raw.Name)
			}
		}
		if what != "" {
			return ir.SkipDir
		}
		return nil
	})
	return what
}

// isOwnReceiver reports whether e is the `this` of a method of comp, in
// whose body every name a default reads is in scope.
func isOwnReceiver(e ir.Expr, comp *ir.Component) bool {
	id, ok := e.(*ir.Ident)
	if !ok {
		return false
	}
	p, ok := id.Sym.Raw.(*ir.Param)
	return ok && p.Receiver && p.Type != nil && p.Type.Decl.Raw == ir.Symbol(comp)
}

// refuseVarHandlers reports a handler written on a var. `var x = 0 @change {
// … }` ran its block after each assignment to x; an effect keyed on x reports
// every write to it, a list's push and an element's field included, which an
// assignment hook could not see, so it is the one way to say this. The grammar
// still reads the handler so that the error can name its replacement.
func (c *checker) refuseVarHandlers(spec ast.VarSpec, name string) {
	for _, h := range spec.Handlers {
		c.error(h.Pos, "a var takes no handler; to run code after a write to %s, write effect(on=%s, @update(v) { … })", name, name)
	}
}

// isAliasDecl reports whether stmt declares an alias, `struct Name = Type`.
func isAliasDecl(stmt ast.Stmt) bool {
	switch s := stmt.(type) {
	case *ast.StructDef:
		return s.Alias != nil
	case *ast.EnumDef:
		return s.Alias != nil
	case *ast.UnitDef:
		return s.Alias != nil
	}
	return false
}
