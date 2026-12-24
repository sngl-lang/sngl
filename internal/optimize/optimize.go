package optimize

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/buildhost"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/imports"
	"duckfam.us/sngl/internal/interp"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/internal/trust"
	"duckfam.us/sngl/ir"
)

// schemeRunnableAtRuntime reports whether a target written in language `lang`
// can emit a working runtime call to a function imported via the given scheme.
// When false, a scheme-import value MUST be resolved at build time (const
// fold); a fold failure cannot be salvaged and must abort the build rather
// than emit broken output. Today only Go-language targets call go:, c:
// functions natively, and only JS targets call js: natively. (The html
// platform additionally bridges go: to wasm for explicitly runtime-used
// functions, but that path is selected in html codegen, not here — a const
// fold failure on html still has no runtime to fall back to.)
func schemeRunnableAtRuntime(scheme, lang string) bool {
	switch scheme {
	case "go", "c":
		return lang == "go"
	case "js":
		return lang == "js"
	}
	return false
}

// callsC reports whether a program in lang can hand C a value to hold.
func callsC(lang string) bool { return lang == "go" || lang == "c" }

// Config holds compile-time constants for the optimization pass.
type Config struct {
	Platform string // "html", "bubbletea"
	Language string // "js", "go"
	Dir      string // project directory (for compile-time go run execution)
	App      string // output name, what a store keeps its values under (store._app)

	// NoCacheBust disables content-hash filename mangling for file: assets
	// resolved during folding. Default false (cache-busting enabled).
	NoCacheBust bool

	// FileAssets is populated by Optimize with file: assets that need
	// copying to the output directory.
	FileAssets []FileAsset

	// Cache memoizes compile-time evaluation. Set it to share one across the
	// targets of a build; left nil, Optimize allocates one for this Config,
	// which is what confines a folded value to the compilation that folded it.
	Cache *EvalCache

	// Trust is what this build may run of the project's own code: an
	// evaluated go: or js: package, and a build-time function's reads of the
	// host. Nil refuses all of it, so a caller that never thought about it
	// runs nothing a repository brought.
	Trust *trust.Policy

	// Warnings are what the optimizer has to say that does not stop the
	// build: a call it was not allowed to evaluate, on a target that calls it
	// at run time instead. Optimize appends to it.
	Warnings []ir.Diagnostic

	// refused tallies the evaluated packages a grant was missing for, by
	// package, across both Optimize calls of a target; warned is what has been
	// reported of it.
	refused map[string]*refusedPkg
	warned  map[string]bool

	// nativeErr records, per scheme, that this build's round loop failed as a
	// whole — a build error, a timeout — rather than for any one call. The
	// batches are independent programs, so a go: failure is no answer for a
	// js: call. It is not cached with the calls: the next target's Config
	// starts clean and retries.
	nativeErr map[string]error

	// folded holds the imported packages an earlier Optimize with this Config
	// folded. Lowering writes nothing into one that a backend emits as it
	// stands: what the program calls of it, passLibFuncs moves into the
	// program's own lists, where the next fold reaches it.
	folded map[*ir.Package]bool
	// foldedDecl holds each library declaration folded where it stands.
	foldedDecl map[ir.Symbol]bool
	// pristine is the body of each library function as it stood before it
	// was folded where it stands, which a call folded ahead of lowering is
	// inlined from (inlinedBody) or reduced from (reducedCall); nil for one
	// whose body is neither.
	pristine map[*ir.Func][]ir.Stmt
	// runs counts the Optimize calls made with this Config: the second runs
	// on what lowering left.
	runs int

	// nativeSettled records that compile-time evaluation of this build's
	// native calls has already run. Every caller optimizes twice with one
	// Config (before and after lowering), and by the second call every value
	// is cached — so the second must not clone a fully expanded IR just to
	// discover nothing. Should lowering somehow produce a new foldable call,
	// requestPureNativeFunc evaluates it on its own: the same approximation
	// hasUnresolvedNativeCall is allowed.
	nativeSettled bool

	// reach is what the first Optimize found the target to reach, kept for
	// the question a fold asks of it after: whether anything provides a
	// compile-time context (evalExpr).
	reach *ir.Reached
}

// storeEphemeralID is sngl:internal/store's build-only probe: a store keeps
// values in memory rather than in the platform's place.
const storeEphemeralID = "store._ephemeral"

// storeAppID is sngl:internal/store's build-only name: what a store keeps its
// values under.
const storeAppID = "store._app"

// FileAsset records a file that must be copied to the output directory.
type FileAsset struct {
	SrcPath string // absolute path on disk
	OutPath string // relative path in output (e.g. "assets/sngl.svg")
	Data    []byte // file contents read at fold time; pass-through to codegen
}

// evalCtx carries state needed during optimization.
type evalCtx struct {
	platform string
	language string
	// reach is Config.reach; nil where no build's reach is known, and then
	// no context read folds.
	reach         *ir.Reached
	dir           string
	noCacheBust   bool
	noTernary     bool
	pkg           *ir.Package
	nativeImports map[string]*ir.NativeImport // lazily built from pkg.Imports
	nativeSchemes map[string]string           // import alias → scheme ("go", "js", ...)
	fileAssets    []FileAsset
	// native collects the pure native calls this pass could not answer from
	// cache. Non-nil only during a probe pass (see evalNativeRounds); a pass
	// over the real package runs with every needed value already cached.
	native *nativeEval
	// cache is Config.Cache: what this compilation has already evaluated.
	cache *EvalCache
	// nativeErr is Config.nativeErr: the batch failure this build already hit,
	// per scheme.
	nativeErr map[string]error
	// nodeHandles maps a component instance's `#id` binding to the node, built
	// once per package rather than walked per select. Nil until the first fold
	// asks.
	nodeHandles    map[*ir.Var]*ir.NodeInst
	nodeHandlesSet bool
	// reachedIDs is every node handle a test reaches through (ir.ReachedHandles),
	// whose instance a splice here would leave the lowering no record of. Nil
	// until the first splice asks.
	reachedIDs    map[*ir.Var]bool
	reachedIDsSet bool
	// nullTested is every `#id` a test null-tests
	// (ir.NullTestedIDs). Nil until the first splice asks.
	nullTested    map[string]bool
	nullTestedSet bool
	// propRead is every `#id` a test reads a prop of (ir.PropReadIDs). Nil
	// until the first splice asks.
	propRead    map[string]bool
	propReadSet bool
	// foldingProp is the node props currently being folded, so a prop that
	// reads itself stops rather than recursing. Built in foldPkg so that every
	// child ctx shares the one map: created on first use instead, a child
	// taken before that gets nil and makes its own.
	foldingProp map[nodeProp]bool
	// evaluatingConst is the consts whose initializer is being evaluated, so
	// one that reads itself stops rather than recursing. Same shape and same
	// place as foldingProp, for the same reason.
	evaluatingConst map[*ir.Var]bool
	// sharedConsts are the root package's consts a reference keeps naming
	// (sharedAggregateConsts); copyShared is set while folding a position
	// that copies them anyway (foldOwned). writes is shared by every child.
	sharedConsts map[*ir.Var]bool
	copyShared   bool
	writes       *writesAnalysis
	values       map[ir.Symbol]any     // const vars, params, and loop vars → evaluated values
	inlining     map[*ir.Component]int // recursion guard for component call inlining
	// inlineCapped records that maxInlineDepth stopped a component expansion
	// rather than the recursion folding to its base case. A pointer so it
	// survives child(), which copies the struct: the outermost call of a
	// recursive component is the one that has to see it, and it is set by a
	// child several levels down.
	inlineCapped *bool
	// unrolling says an outer call of a recursive component is waiting to
	// see inlineCapped, and discards what is being folded once it is set
	// (abandoned).
	unrolling     bool
	inliningFuncs map[*ir.Func]bool // recursion guard for function inlining (detects mutual recursion)
	interpDepth   int               // recursion guard for interpretFunc dispatch
	// err holds the first fatal evaluation error (e.g. a native import that
	// failed to evaluate at build time on a platform that requires the value
	// at compile time). Recorded during folding and surfaced by Optimize.
	err error
	// interpEnvs is interpEnv's, one map shared by every child of a run.
	interpEnvs map[*ir.Package]*interp.Env
	// readsCtx memoizes readsContext for the run, shared the same way.
	readsCtx map[*ir.Func]bool
	// unroll and spliced are set only by a Fold. Optimize leaves every loop
	// for the target to emit: a language target writes its own, and a static
	// one gets its loops unrolled one document at a time, after lowering. For
	// spliced see addSplicedNativeImports.
	unroll, spliced bool
	// copiedHandlers and copiedCanvases are what this fold's region has
	// copied that a loop body it shares may name (ownCopy); redraws is
	// whether the package redraws a canvas at all, which a Fold sets.
	copiedHandlers map[*ir.Func]*ir.Func
	copiedCanvases map[*ir.NodeInst]*ir.NodeInst
	redraws        bool
	// answers is what a call of an intrinsic folds to in this fold, by id:
	// the record of the page a document is written for is `pages.current`
	// there (Fold.Answer). Nil everywhere else.
	answers map[string]any
	// host answers sngl:x/gen for the run, and hostMemo memoizes which
	// functions reach it. Nil where the build has no import root.
	host     *buildhost.Host
	hostMemo map[*ir.Func]bool
	// cfg is the run's Config, for what a fold reports back to it.
	cfg *Config
	// run is the Optimize this context folds for; nil in a Fold.
	run *optimizerRun
	// site is the node the program wrote that a library body being folded
	// was spliced in for, invalid outside one. A fold that fails reading the
	// host inside that body is reported there: the call that failed is the
	// library's, and says nothing about which of the program's nodes asked.
	site ast.Pos
}

// child returns a context for folding a nested scope — a for-loop iteration,
// an inlined component body. It copies the parent whole and then replaces only
// the state a nested fold must not share: the value bindings it is about to add
// to, and the component recursion guard it increments.
//
// Copy the parent whole, deliberately: a field added to evalCtx is then carried
// into every nested fold with no edit here or at any call site. The one that
// was not — the compile-time request collector — cost the docs site every
// highlighted code block, with no error to show for it, because a nested fold
// that cannot record a request just leaves the value out.
func (ctx *evalCtx) child() *evalCtx {
	c := *ctx
	c.values = make(map[ir.Symbol]any, len(ctx.values)+2)
	maps.Copy(c.values, ctx.values)
	c.inlining = make(map[*ir.Component]int, len(ctx.inlining)+1)
	maps.Copy(c.inlining, ctx.inlining)
	return &c
}

// childInPkg returns a child that folds a body belonging to another package.
// Native-call resolution has to consult that package's imports, so the
// memoized lookup maps are dropped for it to rebuild.
func (ctx *evalCtx) childInPkg(pkg *ir.Package) *evalCtx {
	c := ctx.child()
	c.pkg = pkg
	c.nativeImports, c.nativeSchemes = nil, nil
	c.nodeHandles, c.nodeHandlesSet = nil, false
	return c
}

// optimizerRun threads cross-package state across a single Optimize call so
// that imports are folded once even when reached via diamond import paths.
type optimizerRun struct {
	cfg        *Config
	done       map[*ir.Package]bool
	fileAssets []FileAsset
	err        error // first fatal eval error across root + imports
	native     *nativeEval
	root       *ir.Package
	writes     *writesAnalysis
	interpEnvs map[*ir.Package]*interp.Env
	readsCtx   map[*ir.Func]bool
	host       *buildhost.Host
	hostMemo   map[*ir.Func]bool
	// reach is what the root reaches of the packages it imports; foldPkg
	// folds nothing else of theirs.
	reach *ir.Reached
	// ctxs is each package's context, its consts evaluated.
	ctxs map[*ir.Package]*evalCtx
	// rootFuncs is the root's function list, and refolded each of them this
	// run has folded.
	rootFuncs, refolded map[*ir.Func]bool
	// wraps memoizes wrapsNatives by the body asked of.
	wraps map[ir.Expr]bool
	// made is Config.runs when a run kept for the folds lowering asks for
	// was made.
	made int
}

// maxEvalRounds bounds the round loop. Every round either caches a value for
// each pending call or caches the reason it has none, so the loop terminates
// on its own; the bound is here so a bug in that invariant fails with a
// message instead of spinning.
const maxEvalRounds = 10

// Optimize mutates pkg in place: evaluates constant expressions, inlines pure
// functions, eliminates dead branches and platform mismatches, and removes
// unreferenced declarations. Imported packages are folded recursively
// (Phases 1+2 only) so that bodies inlined from imported components fold
// against their own package consts. Phase 3 runs only on the root package.
//
// No loop is unrolled here, for any target; Documents does that for a static
// one.
func Optimize(pkg *ir.Package, cfg *Config) error {
	ir.InstallOverlay(pkg)
	if cfg.Cache == nil {
		cfg.Cache = NewEvalCache()
	}
	// An override is the body a call runs on this target, so it has to be in
	// place before anything folds or inlines against it. Lowering swaps the
	// rest; this moves only what already has a body to replace.
	reach := ir.ReachedFrom(pkg, cfg.Platform, cfg.Language)
	ir.SpecializeOverriddenBodies(pkg, cfg.Platform, cfg.Language, reach)
	// A phase reads the bodies of the program's declarations where they
	// stand, so a shared build has none of them unread.
	ir.ResolveLists(pkg)
	if cfg.runs == 0 {
		cfg.reach = reach
		// Before a fold or an inlining removes the node that names one.
		ir.NoteReachedMarks(pkg, cfg.Platform, cfg.Language)
	}
	// A data family's slot is read as the list its call site's population
	// renders, built before anything folds: the prop is otherwise unwritten,
	// and would fold to its empty default. A second run finds no population
	// left to read.
	if err := lower.DataFamilies(pkg, reach, func(owner *ir.Component, fn *ir.Func) {
		checker.AnalyzeSynthesizedFunc(pkg, owner, fn)
	}); err != nil {
		return err
	}
	// A record an intrinsic reads by field name is the map its runtime takes,
	// converted before the shake so its struct is declared by no target.
	if err := lower.RecordArgs(pkg); err != nil {
		return err
	}
	// A pure native call can only fold once a subprocess has computed it, and
	// building that subprocess is worth doing once for the whole batch. Learn
	// the batch from throwaway passes over a clone, then fold pkg itself with
	// every value already in hand.
	if !cfg.nativeSettled && hasPureNativeFuncs(pkg, cfg) && hasUnresolvedNativeCall(pkg, cfg) {
		if err := evalNativeRounds(pkg, cfg); err != nil {
			return err
		}
	}
	first := !cfg.nativeSettled
	cfg.nativeSettled = true
	cfg.runs++
	if first {
		defer func() {
			// One run for the folds lowering asks for: a package's consts
			// are evaluated once for them, not once a declaration.
			var run *optimizerRun
			ir.SetReachedHook(pkg, func(decls []ir.Symbol) {
				if run == nil || cfg.runs != run.made {
					run = newRun(pkg, cfg, nil, nil)
					run.made = cfg.runs
				}
				foldReached(run, decls)
			})
			ir.NoteReached(pkg)
		}()
	}
	if err := optimizeIR(pkg, cfg, nil, reach); err != nil {
		// A refusal written where the build had no target in hand names
		// this one's, as lower.Lower does.
		if d, ok := errors.AsType[*ir.TargetDeclined](err); ok && d.Target == "" {
			d.Target = cfg.Platform
		}
		return err
	}
	if err := reportRefused(cfg); err != nil {
		return err
	}
	return declineUnrunnableNative(pkg, cfg)
}

// Shake removes what a pass after the last Optimize left nothing reaching.
func Shake(pkg *ir.Package, cfg *Config) error {
	return shakeUnused(pkg, codegen.PlatformRendersViewStatically(cfg.Platform, cfg.Language))
}

// declineUnrunnableNative declines a program that still calls a go: or js:
// function once folding is done, on a build whose language cannot call that
// scheme at run time: what folding did not answer the program would have to
// call, and `fetchHello` from a TypeScript module emitted into Go is a name
// nothing declares. A call refused evaluation was answered by reportRefused;
// this is the one that was never eligible -- async, impure, or reading what
// the build does not have.
//
// html is the exception for both: its handlers are JavaScript whatever the
// language, and it bridges go: to wasm. android bridges go: imports to golib.
func declineUnrunnableNative(pkg *ir.Package, cfg *Config) error {
	scheme := map[*ir.Func]string{}
	varScheme := map[*ir.Var]string{}
	for _, imp := range pkg.Imports {
		if imp.Native == nil {
			continue
		}
		s, _ := imports.ParseScheme(imp.Path)
		if s != "go" && s != "js" || schemeRunnableAtRuntime(s, cfg.Language) || cfg.Platform == "html" || s == "go" && cfg.Platform == "android" {
			continue
		}
		for _, fn := range imp.Native.Funcs {
			scheme[fn] = imp.Path
		}
		for _, v := range imp.Native.Vars {
			varScheme[v] = imp.Path
		}
	}
	// A declaration marked as another language's -- `#[js.native("btoa")]`
	// -- with no spelling in the language the build's handlers are written
	// in. C's is passCMarshal's (Features.CCalls).
	// html writes the page's script whatever the language, and a Go server's
	// code beside it in an `html.server`, where which a call lands in is html's
	// own to say (declineGoNatives); under any other language it is all the
	// page's, and a third language's -- Kotlin's -- is neither side's.
	handlers := cfg.Language
	if cfg.Platform == "html" && cfg.Language != "go" {
		handlers = "js"
	}
	marked := func(f *ir.Foreign) (string, bool) {
		// Marked is a #[foreign] correspondence, still the program's own
		// declaration, which the backend emits.
		if f.Scheme == "" || f.Scheme == "c" || f.Marked || cfg.Platform == "html" && handlers != "js" && (f.Scheme == "go" || f.Scheme == "js") || f.In(handlers) != nil {
			return "", false
		}
		return f.Scheme, true
	}
	// A call, or the function handed on as a value for something else to
	// call: `run(api.fetchHello)`.
	var declined error
	decline := func(fn *ir.Func, at ast.Pos) {
		path, ok := scheme[fn]
		if !ok {
			path, ok = marked(&fn.Foreign)
		}
		if !ok || declined != nil {
			return
		}
		pos := ""
		if at.IsValid() {
			pos = at.String() + ": "
		}
		declined = ir.Decline(cfg.Platform, "%s%s is %s's, and a %q build cannot call it at run time", pos, fn.Name, path, cfg.Language)
	}
	// skip are the nodes of what the build renders nowhere, nil until a
	// decline is found: only then is it worth asking.
	var skip map[ir.Node]bool
	scan := func(n ir.Node) error {
		if skip[n] {
			return nil
		}
		switch x := n.(type) {
		case *ir.Call:
			if x.Func.In(pkg) != nil && x.AST != nil {
				decline(x.Func.In(pkg), callStart(x.AST))
			} else if x.Func.In(pkg) != nil {
				decline(x.Func.In(pkg), ast.Pos{})
			}
		case *ir.Ident:
			// `lib.limit`: a const a module declares is read where the program
			// runs, which is no more this build's than a call is.
			if v, ok := x.Sym.In(pkg).(*ir.Var); ok && declined == nil {
				path, ok := varScheme[v]
				if !ok {
					path, ok = marked(&v.Foreign)
				}
				if ok {
					pos := ""
					if x.SelAST != nil {
						pos = x.SelAST.Pos.String() + ": "
					} else if x.AST != nil && x.AST.Pos.IsValid() {
						pos = x.AST.Pos.String() + ": "
					}
					declined = ir.Decline(cfg.Platform, "%s%s is %s's, and a %q build cannot read it at run time", pos, v.Name, path, cfg.Language)
				}
			}
			if fn, ok := x.Sym.In(pkg).(*ir.Func); ok {
				// A member of another package is written as a select, which
				// is where its position is (Ident.SelAST).
				var at ast.Pos
				switch {
				case x.SelAST != nil:
					at = x.SelAST.Pos
				case x.AST != nil:
					at = x.AST.Pos
				}
				decline(fn, at)
			}
		}
		if declined != nil {
			return ir.SkipAll
		}
		return nil
	}
	_ = ir.Walk(pkg, scan)
	if declined == nil {
		return nil
	}
	// A call only a component the build renders nowhere makes is no call
	// of this build's: the lowering drops the component. So the decline
	// stands only where it is outside every such component, and outside the
	// default of a context nothing reads, dropped with it.
	skip = ir.UnrenderedNodes(pkg, cfg.Language)
	if skip == nil {
		skip = map[ir.Node]bool{}
	}
	unreadDefaults(pkg, skip)
	if len(skip) == 0 {
		return declined
	}
	declined = nil
	_ = ir.Walk(pkg, scan)
	return declined
}

func unreadDefaults(pkg *ir.Package, out map[ir.Node]bool) {
	read := map[*ir.Context]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if r, ok := n.(*ir.ContextRead); ok {
			read[r.Ref.In(pkg)] = true
		}
		return nil
	})
	for _, ctx := range pkg.Contexts {
		if read[ctx] || ctx.Default == nil {
			continue
		}
		_ = ir.Walk(ctx.Default, func(n ir.Node) error {
			switch n.(type) {
			case *ir.Call, *ir.Ident:
				out[n] = true
			}
			return nil
		})
	}
}

// evalNativeRounds discovers and evaluates every pure native call reachable
// from pkg. Each round folds a fresh clone — folding is destructive, and a
// pass that left a call unfolded cannot be resumed — and hands the calls it
// could not answer to one generated program.
func evalNativeRounds(pkg *ir.Package, cfg *Config) error {
	probe := *cfg
	probe.FileAssets = nil // a discarded pass must not report assets

	var pending []*nativeRequest
	for range maxEvalRounds {
		ne := &nativeEval{}
		cloneStart := time.Now()
		clone := ir.ClonePackage(pkg)
		slog.Debug("consteval probe clone", "duration", time.Since(cloneStart))
		if err := optimizeIR(clone, &probe, ne, nil); err != nil {
			// Not final: the same fold runs again on the real package once the
			// values are in, and reports it then if it still fails.
			slog.Debug("consteval probe", "err", err)
		}
		if len(ne.order) == 0 {
			return nil
		}
		pending = ne.order
		slog.Info("consteval round", "calls", len(pending))
		if errs := runNativeRequests(cfg.Cache, cfg.Trust, cfg.Dir, ir.IndexNativeDecls(pkg), pending); len(errs) > 0 {
			// Nothing is cached for these calls, so retrying the identical
			// batch would only repeat the failure. The fold reports it per
			// call site, which is where the target's ability to call the
			// scheme at runtime decides whether it is fatal.
			cfg.nativeErr = errs
			return nil
		}
	}

	names := make([]string, 0, len(pending))
	for _, r := range pending {
		names = append(names, r.nativeType)
	}
	return fmt.Errorf("compile-time evaluation did not settle after %d rounds; still pending: %s",
		maxEvalRounds, strings.Join(names, ", "))
}

// hasPureNativeFuncs reports whether the package graph imports any pure
// function a subprocess could evaluate. It is the cheap half of the gate —
// import lists only, no IR walk — and hasUnresolvedNativeCall decides whether
// any such function is actually still called.
func hasPureNativeFuncs(pkg *ir.Package, cfg *Config) bool {
	if cfg.Dir == "" {
		return false
	}
	seen := map[*ir.Package]bool{}
	var walk func(*ir.Package) bool
	walk = func(p *ir.Package) bool {
		if p == nil || seen[p] {
			return false
		}
		seen[p] = true
		for _, imp := range p.Imports {
			if imp.Native != nil {
				for _, f := range imp.Native.Funcs {
					if f.Purity == ir.PurityPure && f.Foreign.Path != "file" && f.Foreign.Unusable == "" {
						return true
					}
				}
			}
			if walk(imp.Pkg) {
				return true
			}
		}
		return false
	}
	return walk(pkg)
}

// optimizeIR is Optimize's single pass. native is non-nil only for a probe
// pass, which records the native calls it could not fold instead of folding
// them.
func optimizeIR(pkg *ir.Package, cfg *Config, native *nativeEval, reach *ir.Reached) error {
	run := newRun(pkg, cfg, native, reach)

	// Phases 1+2 on root and all imports (depth-first, memoized).
	for _, tp := range ir.TargetPackages(pkg) {
		if subCtx := run.foldPkg(tp); subCtx != nil {
			run.fileAssets = append(run.fileAssets, subCtx.fileAssets...)
		}
	}
	rootCtx := run.foldPkg(pkg)
	if run.err != nil && native == nil {
		return run.err
	}
	if rootCtx == nil {
		return nil
	}

	// Phase 3: Dead code elimination (root only). A probe pass is discarded,
	// and pruning unreferenced declarations discovers nothing, so it is skipped
	// there.
	if native == nil {
		start := time.Now()
		if cfg.runs > 1 && callsC(cfg.Language) {
			// Read once the bodies are folded, when a value handed over is
			// more often a literal.
			for _, fn := range settleUnheld(pkg, codegen.PlatformRendersViewStatically(cfg.Platform, cfg.Language)) {
				foldBody(fn, rootCtx.child())
			}
			if rootCtx.err != nil {
				return rootCtx.err
			}
		}
		if err := shakeUnused(pkg, codegen.PlatformRendersViewStatically(cfg.Platform, cfg.Language)); err != nil {
			return err
		}
		slog.Debug("optimize: shake", "duration", time.Since(start))
	}

	// Accumulate file assets across multiple Optimize calls on the same
	// Config. The lowering pipeline runs Optimize twice (pre/post lower);
	// the second pass sees file: consts already folded to string
	// literals and produces no FileAssets, but the resolved assets from
	// the first pass must survive. Dedup by OutPath; new assets from this
	// run win on collision.
	mergeAssets(cfg, append(run.fileAssets, rootCtx.fileAssets...))

	// A probe's own errors are not reported: the same fold runs again on the
	// real package.
	if native != nil {
		return nil
	}
	return rootCtx.err
}

// foldPkg runs Phases 1+2 on pkg and recursively on its imports. Returns the
// pkg's evalCtx (so the caller can run downstream phases against it), or nil
// when pkg has already been folded by this run.
func (r *optimizerRun) foldPkg(pkg *ir.Package) *evalCtx {
	if pkg == nil || r.done[pkg] || pkg != r.root && r.cfg.folded[pkg] {
		return nil
	}
	r.done[pkg] = true
	if pkg != r.root && r.native == nil {
		if r.cfg.folded == nil {
			r.cfg.folded = map[*ir.Package]bool{}
		}
		r.cfg.folded[pkg] = true
	}

	// Recurse imports first so their consts/components are folded by the
	// time we fold this pkg's bodies (which may inline component calls
	// targeting imported components).
	for _, imp := range pkg.Imports {
		if imp.Pkg == nil {
			continue
		}
		// Skip native-scheme shells: they hold no SNGL bodies that the
		// optimizer can act on.
		if imp.Native != nil && len(imp.Pkg.Components) == 0 {
			continue
		}
		if subCtx := r.foldPkg(imp.Pkg); subCtx != nil {
			r.fileAssets = append(r.fileAssets, subCtx.fileAssets...)
		}
	}

	ctx := r.ctxs[pkg]
	if ctx == nil {
		ctx = r.newCtx(pkg)
		if r.ctxs == nil {
			r.ctxs = map[*ir.Package]*evalCtx{}
		}
		r.ctxs[pkg] = ctx
	}
	reached := func(d ir.Symbol) bool {
		if pkg == r.root {
			return true
		}
		// One the build reaches by now and did not when it was made is
		// still the checked declaration, every build's: it is folded when
		// the build takes its own of it (foldReached).
		if sh, ok := d.(interface{ Shared() bool }); ok && sh.Shared() {
			return false
		}
		return r.reach.Has(d) && r.first(d)
	}

	// Phase 1: Evaluate all top-level consts.
	start := time.Now()
	for _, c := range pkg.Consts {
		if c.Init != nil && reached(c) {
			if val, ok := evalExpr(c.Init, ctx); ok {
				ctx.values[c] = val
			}
			c.Init = foldOwned(c.Init, ctx)
		}
	}
	slog.Debug("optimize: consts", "duration", time.Since(start))

	// Phase 2: Fold expressions in all declarations.
	start = time.Now()
	for _, v := range pkg.Vars {
		if reached(v) {
			foldVar(v, ctx)
		}
	}
	// A struct's defaults before the bodies building one: a literal leaving
	// a field out is folded against them (ir.StructField.DefaultFolded).
	for _, s := range pkg.Structs {
		// A library struct's defaults stay as they were checked, in every
		// build: a literal leaving a field out is written from them
		// (unfoldedDefaults), and one folded in some programs and not in
		// others wrote that literal two ways.
		if s.Pkg != nil && s.Pkg.Library || !reached(s) {
			continue
		}
		for _, f := range s.Fields {
			if f.Default != nil {
				f.Default = foldOwned(f.Default, ctx)
			}
		}
	}
	if pkg == r.root {
		for _, f := range pkg.Funcs {
			r.rootFuncs[f] = true
		}
	}
	for _, f := range pkg.Funcs {
		switch {
		case !reached(f):
		case pkg != r.root:
			r.foldFunc(f, ctx)
		case !r.refolded[f]:
			// One a call folded before this was inlined from is folded
			// already (inlinedBody).
			r.refolded[f] = true
			foldBody(f, ctx)
		}
	}
	for _, e := range pkg.Enums {
		if !reached(e) {
			continue
		}
		for _, m := range e.Members {
			if m.Value != nil {
				m.Value = foldExpr(m.Value, ctx)
			}
		}
	}
	// A context default is spliced into a synthesized Var by passContext, which
	// runs after this; folding it here is the only chance it gets.
	for _, c := range pkg.Contexts {
		if c.Default != nil && reached(c) {
			c.Default = foldOwned(c.Default, ctx)
		}
	}
	for _, o := range pkg.Outputs {
		if o.Options != nil {
			if st, ok := foldExpr(o.Options, ctx).(*ir.StructLit); ok {
				o.Options = st
			}
		}
	}
	pkg.Body = foldStmts(pkg.Body, ctx)
	for _, comp := range pkg.Components {
		if reached(comp) {
			foldComponent(comp, ctx)
		}
	}
	slog.Debug("optimize: fold", "duration", time.Since(start))

	if ctx.err != nil && r.err == nil {
		r.err = ctx.err
	}
	return ctx
}

// first reports whether the library declaration d has yet to be folded
// where it stands, and records that it now is. A probe folds a clone and
// records nothing.
func (r *optimizerRun) first(d ir.Symbol) bool {
	if r.native != nil {
		return true
	}
	if r.cfg.foldedDecl == nil {
		r.cfg.foldedDecl = map[ir.Symbol]bool{}
	}
	if r.cfg.foldedDecl[d] {
		return false
	}
	r.cfg.foldedDecl[d] = true
	return true
}

// baseCtx is the context a declaration of the library package p folds in:
// p's own, its consts evaluated. Nil for the root and for a program's package.
func (r *optimizerRun) baseCtx(p *ir.Package) *evalCtx {
	if p == nil || !p.Library {
		return nil
	}
	p = ir.Of(r.root, p)
	if p == r.root {
		return nil
	}
	if ctx := r.ctxs[p]; ctx != nil {
		return ctx
	}
	ctx := r.newCtx(p)
	for _, c := range p.Consts {
		if c.Init != nil {
			if val, ok := evalExpr(c.Init, ctx); ok {
				ctx.values[c] = val
			}
		}
	}
	if r.ctxs == nil {
		r.ctxs = map[*ir.Package]*evalCtx{}
	}
	r.ctxs[p] = ctx
	return ctx
}

// foldLib folds the library declaration d where it stands, once in a build
// and before anything reads its body: a body is inlined by its shape, so one
// read before it was folded and after answered differently.
func (r *optimizerRun) foldLib(d ir.Symbol) {
	var base *evalCtx
	switch x := d.(type) {
	case *ir.Func:
		base = r.baseCtx(x.Pkg)
	case *ir.Component:
		base = r.baseCtx(x.Pkg)
	}
	if base == nil || !r.first(d) {
		return
	}
	// The package's own context, as foldPkg folds each of its declarations
	// in one: a copy of it a declaration copied every const's value.
	ctx := base
	was := ctx.err
	ctx.err = nil
	n := len(ctx.fileAssets)
	switch x := d.(type) {
	case *ir.Func:
		r.foldFunc(x, ctx)
	case *ir.Component:
		foldComponent(x, ctx)
	}
	r.fileAssets = append(r.fileAssets, ctx.fileAssets[n:]...)
	ctx.fileAssets = ctx.fileAssets[:n]
	if ctx.err != nil && r.err == nil {
		r.err = ctx.err
	}
	ctx.err = was
}

// foldFunc folds the library function f where it stands, keeping what its
// body was for the calls inlined ahead of lowering.
func (r *optimizerRun) foldFunc(f *ir.Func, ctx *evalCtx) {
	if r.native == nil && r.cfg.runs < 2 {
		if r.cfg.pristine == nil {
			r.cfg.pristine = map[*ir.Func][]ir.Stmt{}
		}
		if _, ok := r.cfg.pristine[f]; !ok {
			var body []ir.Stmt
			if reducible(f.Block) && (len(f.Block) == 1 || bodyUsesNativeCall(ctx.pkg, f)) {
				body = cloneStmts(f.Block)
			}
			r.cfg.pristine[f] = body
		}
	}
	foldBody(f, ctx)
}

// inlinedBody is the expression a call of f is inlined as, before its
// parameters are bound, and whether it has one: the single value its body
// returns.
//
// A library function's is read at a moment no program decides. Ahead of
// lowering it is the body as the build first held it, whether or not the
// build has folded the function where it stands since: a wrapper's branches
// settle against the call's arguments, which its own fold cannot know, and
// which of two functions a build folded first is the program's. After
// lowering it is the body lowering left, folded: the function is folded
// before the call is, whatever order the program's list holds them in.
func (ctx *evalCtx) inlinedBody(f *ir.Func) (ir.Expr, bool) {
	body := ctx.bodyOf(f)
	if len(body) != 1 {
		return nil, false
	}
	ret, ok := body[0].(*ir.Return)
	if !ok || ret.Value == nil {
		return nil, false
	}
	return ret.Value, true
}

// bodyOf is the statements inlinedBody reads f's from.
func (ctx *evalCtx) bodyOf(f *ir.Func) []ir.Stmt {
	r := ctx.run
	if r != nil && r.native == nil && f.Pkg != nil && f.Pkg.Library {
		if r.cfg.runs < 2 {
			if body, ok := r.cfg.pristine[f]; ok {
				return body
			}
		} else if base := r.ctxs[r.root]; base != nil && !f.Frozen && r.rootFuncs[f] && !r.refolded[f] {
			r.refolded[f] = true
			foldBody(f, base.child())
		}
	}
	return f.Block
}

// foldReached folds, where it stands, each library declaration of decls that
// has not been: one the build first reached after its packages were folded.
func foldReached(run *optimizerRun, decls []ir.Symbol) {
	for _, d := range decls {
		run.foldLib(d)
	}
	mergeAssets(run.cfg, run.fileAssets)
	run.fileAssets = nil
}

// newRun is the state of one fold over pkg.
func newRun(pkg *ir.Package, cfg *Config, native *nativeEval, reach *ir.Reached) *optimizerRun {
	run := &optimizerRun{
		cfg:        cfg,
		done:       map[*ir.Package]bool{},
		native:     native,
		root:       pkg,
		interpEnvs: map[*ir.Package]*interp.Env{},
		readsCtx:   map[*ir.Func]bool{},
		hostMemo:   map[*ir.Func]bool{},
		reach:      reach,
		rootFuncs:  map[*ir.Func]bool{},
		refolded:   map[*ir.Func]bool{},
		wraps:      map[ir.Expr]bool{},
		writes:     newWritesAnalysis(pkg, cfg.Platform, cfg.Language),
	}
	if cfg.Dir != "" {
		run.host = buildhost.New(cfg.Trust, cfg.Dir, pkg, nil)
	}
	return run
}

// mergeAssets adds the file assets a fold resolved to those the Config
// holds, the new ones winning by OutPath.
func mergeAssets(cfg *Config, newAssets []FileAsset) {
	if len(newAssets) == 0 {
		return
	}
	seen := make(map[string]bool, len(newAssets))
	for _, fa := range newAssets {
		seen[fa.OutPath] = true
	}
	merged := slices.Clone(newAssets)
	for _, fa := range cfg.FileAssets {
		if !seen[fa.OutPath] {
			merged = append(merged, fa)
		}
	}
	cfg.FileAssets = merged
}

func (r *optimizerRun) newCtx(pkg *ir.Package) *evalCtx {
	ctx := &evalCtx{
		cache:           r.cfg.Cache,
		native:          r.native,
		nativeErr:       r.cfg.nativeErr,
		platform:        r.cfg.Platform,
		language:        r.cfg.Language,
		reach:           r.cfg.reach,
		dir:             r.cfg.Dir,
		noCacheBust:     r.cfg.NoCacheBust,
		noTernary:       pkg.NoTernary,
		pkg:             pkg,
		values:          make(map[ir.Symbol]any),
		inliningFuncs:   make(map[*ir.Func]bool),
		foldingProp:     make(map[nodeProp]bool),
		evaluatingConst: make(map[*ir.Var]bool),
		inlineCapped:    new(bool),
		writes:          r.writes,
		interpEnvs:      r.interpEnvs,
		readsCtx:        r.readsCtx,
		host:            r.host,
		hostMemo:        r.hostMemo,
		cfg:             r.cfg,
		run:             r,
	}
	// Only the root's: a backend emits the package it compiles, and an
	// imported package's const reached through an inlined body has no
	// declaration in the output to name.
	if pkg == r.root {
		ctx.sharedConsts = sharedAggregateConsts(pkg)
	}
	// store._ephemeral is true for a test build and the interpreter, false for
	// a shipped program: a store (sngl:store/settings, sngl:store/secret)
	// branches on it so each build emits only the memory path or the platform
	// path. Seeded here so every inlined store body folds it away -- it is
	// BuildOnly, and a call that reached codegen would be refused.
	app := r.cfg.App
	if app == "" {
		app = "sngl-app"
	}
	// Ephemeral for a test build and the interpreter, not for a shipped
	// program. html answers `--lang none` with a static page of its own
	// (GeneratesUntranslated), so it is a shipped target though its language
	// does not translate; only a platform that renders nothing is the
	// interpreter.
	interpreted := !codegen.Translates(r.cfg.Language) && !codegen.GeneratesUntranslated(r.cfg.Platform)
	ctx.answers = map[string]any{
		storeEphemeralID: codegen.BuildsTests(r.root) || interpreted,
		storeAppID:       app,
	}
	return ctx
}

func foldVar(v *ir.Var, ctx *evalCtx) {
	if v.Init != nil {
		v.Init = foldOwned(v.Init, ctx)
	}
}

func foldComponent(comp *ir.Component, ctx *evalCtx) {
	for p := range comp.ValueProps() {
		if p.Default != nil {
			p.Default = foldOwned(p.Default, ctx)
		}
	}
	for _, v := range comp.Vars {
		foldVar(v, ctx)
	}
	for _, f := range comp.Funcs {
		foldBody(f, ctx)
	}
	comp.Stmts = foldStmts(comp.Stmts, ctx)
}

// getNativeImports lazily builds the native imports map from the IR package.
// The *ir.NativeImport was already populated during checking, so we don't
// re-resolve via the scheme importer — we just index by alias.
func (ctx *evalCtx) getNativeImports() map[string]*ir.NativeImport {
	if ctx.nativeImports != nil {
		return ctx.nativeImports
	}
	ctx.nativeImports = make(map[string]*ir.NativeImport)
	ctx.nativeSchemes = make(map[string]string)
	if ctx.pkg == nil {
		return ctx.nativeImports
	}
	for _, imp := range ctx.pkg.Imports {
		if imp.Native == nil {
			continue
		}
		ctx.nativeImports[imp.Alias] = imp.Native
		if scheme, _ := imports.ParseScheme(imp.Path); scheme != "" {
			ctx.nativeSchemes[imp.Alias] = scheme
		}
	}
	if ctx.spliced {
		ctx.addSplicedNativeImports()
	}
	return ctx.nativeImports
}

// addSplicedNativeImports binds the native import aliases of the packages pkg
// imports, where pkg does not bind the alias itself. After lowering, a
// component from another package has been spliced into the body that renders
// it, and a native call in it names the alias its own file imported. An alias
// two packages bind to different paths is left unbound rather than guessed.
func (ctx *evalCtx) addSplicedNativeImports() {
	found := map[string]*ir.Import{}
	ambiguous := map[string]bool{}
	seen := map[*ir.Package]bool{ctx.pkg: true}
	queue := []*ir.Package{ctx.pkg}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, imp := range p.Imports {
			if imp.Native != nil && p != ctx.pkg {
				if _, own := ctx.nativeImports[imp.Alias]; !own {
					if prev, ok := found[imp.Alias]; ok && prev.Path != imp.Path {
						ambiguous[imp.Alias] = true
					} else {
						found[imp.Alias] = imp
					}
				}
			}
			if imp.Pkg != nil && !seen[imp.Pkg] {
				seen[imp.Pkg] = true
				queue = append(queue, imp.Pkg)
			}
		}
	}
	for alias, imp := range found {
		if ambiguous[alias] {
			continue
		}
		ctx.nativeImports[alias] = imp.Native
		if scheme, _ := imports.ParseScheme(imp.Path); scheme != "" {
			ctx.nativeSchemes[alias] = scheme
		}
	}
}

// nodeForHandle is the instance of a `root` member -- a window -- that v's
// `#id` declared, or nil. The map is built on the first ask and reused: fold
// asks for every node handle a program selects off, and nil is the answer for
// every widget, whose props passNodePropReads answers by what the primitive it
// renders keeps.
func (ctx *evalCtx) nodeForHandle(v *ir.Var) *ir.NodeInst {
	if !ctx.nodeHandlesSet {
		ctx.nodeHandlesSet = true
		_ = ir.Walk(ctx.pkg, func(n ir.Node) error {
			inst, ok := n.(*ir.NodeInst)
			if !ok || inst.Handle == nil || inst.Component.In(ctx.pkg) == nil || isPrimitiveDecl(inst.Component.In(ctx.pkg)) || inst.Component.In(ctx.pkg).Family.In(ctx.pkg) == nil || !ir.IsSurfaceFamily(inst.Component.In(ctx.pkg).Family.In(ctx.pkg)) {
				return nil
			}
			if ctx.nodeHandles == nil {
				ctx.nodeHandles = map[*ir.Var]*ir.NodeInst{}
			}
			if _, dup := ctx.nodeHandles[inst.Handle]; !dup {
				ctx.nodeHandles[inst.Handle] = inst
			}
			return nil
		})
	}
	return ctx.nodeHandles[v]
}

// isPrimitiveDecl reports whether c is rendered by a target rather than
// composed: an #[intrinsic] primitive, a wildcard element or a builtin node.
func isPrimitiveDecl(c *ir.Component) bool {
	return c.Primitive() || c.Builtin != ""
}

// oneWayProp reports whether c declares field as a one-way prop: a two-way
// one is a cell the host writes, which the expression its call site gave
// only starts.
func oneWayProp(c *ir.Component, field string) bool {
	for p := range c.ValueProps() {
		if p.Name == field {
			return !p.TwoWay() && c.Reports(field) == nil
		}
	}
	return false
}

// nodeProp names one prop of one node, for the self-reference guard.
type nodeProp struct {
	node  *ir.NodeInst
	field string
}
