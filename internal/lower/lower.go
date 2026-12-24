package lower

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"duckfam.us/sngl/internal/imports"
	"duckfam.us/sngl/ir"
)

// pass is one lowering pass: a name, a predicate over Features for whether it
// runs, and the apply function that mutates pkg in place. apply receives the
// whole record so a pass can branch on a capability other than its own --
// passDeclarative asks whether Lambda is held before lifting promoted
// handlers.
//
// The name is the pass's, not a field's. It was the Caps field the predicate
// read, which is why half of them still begin with "No": a name a target reads
// in `dump --list` outlives the record it was taken from, and renaming them is
// a change to that output rather than to this type.
type pass struct {
	name    string
	enabled func(Features) bool
	apply   func(*ir.Package, Features, Options) error
	// seeks is what the pass has nothing to do without: it is skipped where
	// the package holds none of it (census). Zero for a pass that always
	// runs.
	seeks construct
	// keeps says the pass, having run, adds no construct but those in adds,
	// so that a census taken before it still stands.
	keeps bool
	adds  construct
}

// passes is the fixed execution order. Earlier passes may not depend on
// transformations performed by later ones; later passes may.
//
// What this order has to satisfy is stated as data next door, in
// orderConstraints (order.go): each pair carries the reason it exists, and
// TestPassOrderConstraints checks the registry against it. The sequence below
// is not that reason and never was -- most adjacent pairs in it appear in no
// constraint, and swapping one changes nothing any target emits. Place a new
// pass wherever the stated requirements allow; if it has a requirement not yet
// stated, state it there rather than leaving it to position.
var passes = []pass{
	passEventTriggers,
	passEnumReads,
	passMatch,
	passTestInstanceReach,
	passTestReach,
	passTestRefOwner,
	passHoistBodyTypes,
	passHoistState,
	passBuiltinMethods,
	passStringBuilders,
	passUnreadLocals,
	// Before every pass that writes a store of its own: what it copies is
	// what the program wrote. After passHoistState, which turns a view block's
	// local into a var whose initializer it reaches.
	passValueCopy,
	passNativeValues,
	passForeignPrimitive,
	passNavigationValues,
	passNavigationHrefs,
	passPlatformExtensionBody,
	// Before anything inlines a body or appends an argument of its own: a
	// default is written where the call is, and names what the callee's
	// declaration does.
	passReceiverParam,
	passCallDefaults,
	// After passCallDefaults, whose reads of sngl:http's answer it finds the
	// context by; before passUnprovidedContext and passContext.
	passTestAnswer,
	passMonomorphize,
	passNavigation,
	passHandleParams,
	passImplicitState,
	// After it, because which primitive a declaration renders is the override
	// this target supplied; before passInlinePure, which carries a `#id` onto
	// that override's first node and so takes the handle off the declaration
	// whose props the read is answered from.
	passNodePropReads,
	passPropBindings,
	// Before passRefLoop, which makes an `&` loop's element a place this
	// leaves alone, and before anything copies a loop out of its body.
	passLoopIdentity,
	passRefLoop,
	// After passRefLoop, so an element bound with `&` is a place by now.
	passRefParams,
	passRecordArgs,
	passSpreadOnce,
	passViewForElse,
	passBoundaryFailed,
	passUnit,
	// Before anything reads what a literal calls.
	passStartedValues,
	passClosedComputes,
	passAsyncReactive,
	passOwnedState,
	passComputed,
	passLambda,
	passNoListLambdas,
	passPlaceOnce,
	passToggle,
	passUnprovidedContext,
	// Before passContext: a compile-time context folds and specializes rather
	// than threading a hidden parameter, and must be taken off pkg.Contexts so
	// passContext does not also thread it.
	passConstContext,
	passContext,
	passInlinePure,
	// After InlinePure, which splices a component whose node and caller a
	// branch then holds; before NoInlineComponents, which builds the block
	// at run time or splices it.
	passHandleBlocks,
	passNoInlineComponents,
	passUnreadState,
	passMonomorphizeCodecs,
	// Once the inliners have settled every node's ID, before anything copies one.
	passReservedNodeIDs,
	passErrorScope,
	passRecursionDepth,
	passInstanceSlots,
	// After it, which splices a copy per content and so answers its own.
	passSlotEmptyProps,
	passHeardEvents,
	passCanvasInstances,
	// After every pass that elects or copies a component built at run time.
	passCopyKeys,
	// After the inliners, which leave a spliced write the caller's own; before
	// passEffect and passReactivity, which read each write.
	passInstancePlaces,
	// After the inliners, which splice a generic library body at bound types.
	passMonomorphizeEnums,
	// After every pass that copies a body at bound types, and before any that
	// names a struct by its declaration's name: a copy's structs are no
	// package's until this points them at one.
	passAnonStructs,
	passNoImplicitRecv,
	passShapeDraw,
	passCanvasPaint,
	// After passShapeDraw: the call it promotes may be inside a drawing, which
	// is a shape override's handler body by the time that pass has run.
	passLibFuncs,
	passCRefCalls,
	// After every pass that splices a library body -- the inliners, ShapeDraw,
	// LibFuncs -- each of which brings its enum members with it.
	passEnum,
	// After LibFuncs, so that a library helper's spread is lowered with the
	// program's.
	passFlattenStructSpread,
	// After LibFuncs, so a library body the program carries is rewritten
	// with the program's.
	passEntryWrites,
	passCMarshal,
	passDirectCalls,
	passAsyncProps,
	passEffectOutsideKeys,
	passEffect,
	// After the last pass that splices a body at its call site's values.
	passSettle,
	passSlotChildInstances,
	passInstanceEvents,
	// After passInstanceEvents, which leaves only the root's raises, and
	// before the temps passConditionalTemps and passTernary bind for what a
	// raise is handed.
	passTestRootEvents,
	passComponentProps,
	passReactivity,
	passFocusOrder,
	passMatchLate,
	// After the passes that may drop a read of a held argument, and before
	// ConditionalTemps and NoTernary hoist its initializer into temps of
	// their own that settling it would leave behind.
	passPruneHeld,
	passConditionalTemps,
	passTernary,
	passCanvasReactivity,
	passCanvasRedraw,
	passInstanceBodies,
	passDeclarative,
	passNodeEscape,
	passNoRef,
	// After passReactivity, and after everything that rewrites an imperative
	// body: what it splits off onto a goroutine is a finished body, updaters
	// and all. Before the three always-on passes below, which reach a lambda
	// body and so still see inside the two closures it leaves.
	passAsyncOffload,
	// After AsyncOffload, which splits what is started at its first wait.
	passAsyncStart,
	// After AsyncOffload, which starts the work whose writes it posts.
	passOffLoopWrites,
	passIndexedIter,
	passForElse,
	passRenderCatch,
	passErrorCatch,
	passReleaseTemps,
	// After passReactivity's redraws and passEffect's settles, which it drops
	// from what a test sets up before its component mounts.
	passTestMount,
	// After everything that splices a handler or drops an emit, so what
	// reads a write's local is what the build keeps.
	passFoldWrites,
	// After every pass that makes or reads a node operation, each of which it
	// writes as the protocol call it carries.
	passPlacement,
	// After every inliner, which would put a bound operand back.
	passAssertOperands,
	// Last: it reads every body the passes above finished rewriting.
	passMutatedVars,
	passCSE,
	passIterKind,
	// After every pass that reaches a handler through its boundary.
	passBoundaryPassthrough,
	// After the passthrough: what is left to count is what raises or
	// catches, whatever a boundary was given.
	passStampUsage,
	// Last of all: it renames what every pass above declared or copied.
	passReservedNames,
}

// Options controls a single Lower invocation.
type Options struct {
	// StopAfter, when non-empty, stops the pipeline after the named pass
	// runs (matching pass.name, e.g. "NoToggle"). Special value "none"
	// runs no passes — useful for the dump command's "show pre-lowering
	// state" mode. Empty string runs all enabled passes.
	StopAfter string

	// Platform is the active build target's platform identifier (e.g.
	// "html", "gtk4", "fyne"). passPlatformExtensionBody uses it to
	// swap each *ir.Component's matching PlatformOverrides entry into
	// Component.Body. Empty string disables the swap — appropriate for
	// platform-agnostic tools (LSP, format) that should leave abstract
	// stdlib components abstract.
	Platform string

	// Language is the active target's language identifier ("go", "js",
	// "kotlin"). A declaration may be overridden on either axis, and the
	// swap prefers the platform's where both apply.
	Language string

	// RootComponent names the declaration lowering should treat as the
	// program's entry point; empty for every ordinary build, whose root is its
	// windows.
	//
	// It exists for a test build, where the entry point is the component under
	// test rather than the program's own root. Without it the inliner flattens
	// that component into whatever the program renders and renames its state
	// per instance, so the Model has `n__inst0` where the test agent -- written
	// against the declaration -- asks for `n` (#136).
	RootComponent string

	// Tests says the build emits the program's tests, which reach into what
	// their component renders through what the inliner made of it
	// (repointTestReaches). A build that emits none leaves its tests as they
	// were checked, so that nothing a test names is kept alive for them.
	Tests bool

	// ClaimsIntrinsic reports whether the target implements an #[intrinsic]
	// component id from another platform's namespace. A platform primitive is
	// the emitting codegen's dispatch key, so one platform's is meaningless to
	// another -- but a platform may choose to implement someone else's, and
	// this is how it says so. Nil means it claims none.
	ClaimsIntrinsic func(id string) bool

	// RendersNative reports whether the target renders a component a native
	// mark of this scheme names -- a host's own widget, which only the
	// platform built on that host can call. Nil means it renders none.
	RendersNative func(scheme string) bool

	// CalledEntries names the target's #[gen.entry] functions the entry this
	// build writes calls; LibFuncs promotes no other. Nil promotes each.
	CalledEntries func(pkg *ir.Package) []string

	// names numbers what the inliners rename: the `__instN` each substituted
	// component's state and funcs take, and the `__pN` a spliced body's
	// parameter takes where it would shadow a name the call site's code reads
	// (freshenShadowingParams). Shared, because two passes substitute into one
	// emitted namespace -- passInlinePure takes a platform override,
	// passNoInlineComponents takes a user component -- and a counter each had
	// them both start at zero: an override and a component in one owner were
	// emitted as two `hits__inst0`. Set by Lower; a caller's value is
	// overwritten.
	names renamer

	// splices is what passInlinePure spliced of a program component carrying
	// an id. Set by Lower.
	splices *[]splice

	// triggers is each test call passEventTriggers made a call of a trigger,
	// as the test wrote it, for repointTestReaches to restore where the
	// trigger's copy is no method the test can call. Set by Lower.
	triggers map[*ir.Call]ir.Call

	// blockReads is each read of a view block's var passTestReach answered a
	// test's prop read with, for passHoistState to say where the var lives.
	// Set by Lower.
	blockReads blockReads

	// blocks are the components passHoistState made, which passNavigation binds
	// the cells it declares to.
	blocks map[*ir.Component]bool

	// handleCells is the cell behind each prop of an unbound two-way node that
	// a read through the node's `#id` names, by the handle as the program
	// wrote it: passImplicitState leaves the read standing for the inliner,
	// which knows which copy's cell each copy's handle means. Set by Lower.
	handleCells map[*ir.Var]map[string]*ir.Var

	// types is the type set one pass left for the next. Set by Lower.
	types *heldTypes
}

// renamer numbers renamed declarations per name: `hits__inst0` and
// `hits__inst1` are the first two copies of a `hits`, whatever else was
// renamed between them. One sequence for every name made each emitted name
// depend on how many unrelated instances came before it, so a change anywhere
// in a program renumbered everything after it.
type renamer map[string]int

// next is base's next copy under kind: `next("hits", "inst")` is
// `hits__inst0`, then `hits__inst1`.
func (r renamer) next(base, kind string) string {
	k := base + "__" + kind
	n := r[k]
	r[k] = n + 1
	return k + strconv.Itoa(n)
}

// namesOrOwn is the shared renamer, or a private one for a caller that built
// a pass's state directly rather than through Lower -- a unit test.
func namesOrOwn(r renamer) renamer {
	if r == nil {
		return renamer{}
	}
	return r
}

// Lower applies all enabled lowering passes to pkg in execution order,
// mutating pkg in place. feats determines which passes run; opts.StopAfter
// optionally short-circuits the pipeline after a named pass.
//
// Returns an error wrapping the failing pass's name when any pass fails or
// when opts.StopAfter names a pass that does not exist.
func Lower(pkg *ir.Package, feats Features, opts Options) error {
	ir.InstallOverlay(pkg)
	if feats.platform != nil {
		feats.platform = programProtocol(pkg, feats.platform)
		feats.connect = feats.platform.Op(ir.ProtocolConnect)
	}
	switch pkg.CCalls {
	case ir.CCallsDirect:
		// No C declaration is called through its spelling in the build's
		// language: CMarshal converts every call.
		feats.language = ""
	case ir.CCallsPurego:
		feats.language = cPurego
	}
	if opts.StopAfter == "none" {
		return nil
	}
	opts.names = renamer{}
	opts.splices = &[]splice{}
	opts.triggers = map[*ir.Call]ir.Call{}
	opts.blockReads = blockReads{}
	opts.blocks = map[*ir.Component]bool{}
	opts.handleCells = map[*ir.Var]map[string]*ir.Var{}
	opts.types = &heldTypes{}
	if opts.StopAfter != "" {
		known := false
		for _, p := range passes {
			if p.name == opts.StopAfter {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("lower: unknown StopAfter %q (valid: %v)", opts.StopAfter, PassNames())
		}
	}
	// Every component body a backend will emit has to be lowered, and an
	// imported one the inliner leaves standing is such a body: the backend
	// walks the declaration. Passes iterate pkg.Components, so the reachable
	// imported components join that list for the duration and are taken off
	// again afterwards -- what a package *declares* is not what this build
	// *renders*, and codegen asks the first question.
	declared := pkg.Components
	local := make(map[*ir.Component]bool, len(declared))
	for _, c := range declared {
		local[c] = true
	}
	//
	// One that survives inlining stays on the list afterwards, because a
	// backend emitting its body needs its funcs -- a canvas draw function
	// among them. One that is inlined away is taken back off below: what the
	// list means at the end is what this build renders.
	added := reachableForeignComponents(pkg, local, opts.Platform)
	pkg.Components = append(slices.Clone(declared), added...)
	addedSet := make(map[*ir.Component]bool, len(added))
	for _, c := range added {
		addedSet[c] = true
	}
	defer func() {
		if len(addedSet) == 0 {
			return
		}
		still := map[*ir.Component]bool{}
		for _, c := range reachableForeignComponents(pkg, local, opts.Platform) {
			still[c] = true
		}
		pkg.Components = slices.DeleteFunc(pkg.Components, func(c *ir.Component) bool {
			// A component the build renders as a live instance stays, whether
			// or not this second walk can still see the node that elected it:
			// by now that node is a CreateComponent call and not an
			// ir.NodeInst, so the walk finds nothing and the declaration the
			// factory is emitted from was being deleted out from under it.
			return addedSet[c] && !still[c] && !ir.RuntimeInstance(pkg, c)
		})
	}()

	// The same for functions. A method on a struct an imported package
	// declares is called by name in the emitted code, so the definition has to
	// be emitted too -- `state.calc.digit(…)` on a plain object was what came
	// out instead, a call on a method JavaScript never got.
	pkg.Funcs = append(pkg.Funcs, reachableForeignFuncs(pkg)...)

	// And the types those values have. A language that declares its types --
	// Go, Kotlin -- has to be given the declaration of every struct and enum
	// the emitted code names, whichever package wrote it.
	addForeignTypes(pkg)

	// A const or var that *is* a host identifier is taken off the lists a backend
	// emits from, the way `CodegenCtx.AllFuncs` drops a native func: it has no
	// value of its own to declare, and `math.Pi` came out as
	// `var pi float64 = Float64{}` -- a zero for a value that lives on the
	// host, spelled as a type name that is not a Go literal. Here rather than
	// per backend because five of them read pkg.Consts and each would need the
	// same test. Every reference already resolves through ir.Ident.Sym, which
	// holds the declaration and not its place in this list.
	pkg.Consts = slices.DeleteFunc(pkg.Consts, ir.IsHostValue)
	pkg.Vars = slices.DeleteFunc(pkg.Vars, ir.IsHostValue)

	var held census
	for _, p := range passes {
		if !p.enabled(feats) {
			continue
		}
		if p.seeks != 0 && !held.has(pkg, p.seeks) {
			if p.name == opts.StopAfter {
				break
			}
			continue
		}
		// Between passes no declaration the program lists is unread: a pass
		// reads their bodies where they stand.
		ir.ResolveLists(pkg)
		if err := p.apply(pkg, feats, opts); err != nil {
			// A refusal written where the pass had no target in hand names
			// the build's.
			if d, ok := errors.AsType[*ir.TargetDeclined](err); ok && d.Target == "" {
				d.Target = opts.Platform
			}
			return fmt.Errorf("lower: pass %s: %w", p.name, err)
		}
		if err := held.after(pkg, p); err != nil {
			return err
		}
		opts.types.passed()
		if opts.StopAfter != "" && p.name == opts.StopAfter {
			break
		}
	}
	if opts.StopAfter != "" {
		// A dump stopped mid-pipeline is deliberately half-lowered; the
		// invariant is about the IR a backend receives.
		return nil
	}
	if err := verifyTriggersReached(pkg); err != nil {
		return err
	}
	return verifyMutationsAreStatements(pkg)
}

// addForeignTypes appends the structs and enums declared by the program's own
// packages -- the directories it imports -- so a language that declares its
// types has seen every one the emitted code names.
//
// A library's declarations stay out. `Style`, `int` and `color` belong to the
// target, which knows what they are; emitting SNGL's idea of them would put a
// second `Style` in the output beside the one the platform means.
func addForeignTypes(pkg *ir.Package) {
	haveStruct := make(map[*ir.StructDef]bool, len(pkg.Structs))
	for _, s := range pkg.Structs {
		haveStruct[s] = true
	}
	haveEnum := make(map[*ir.EnumDef]bool, len(pkg.Enums))
	for _, e := range pkg.Enums {
		haveEnum[e] = true
	}
	for _, p := range userPackages(pkg) {
		for _, s := range p.Structs {
			if s.Builtin == ir.BuiltinNone && !haveStruct[s] {
				haveStruct[s] = true
				pkg.Structs = append(pkg.Structs, s)
			}
		}
		for _, e := range p.Enums {
			if !haveEnum[e] {
				haveEnum[e] = true
				pkg.Enums = append(pkg.Enums, e)
			}
		}
	}
}

// userPackages is every package the program imports by directory, or by a
// scheme that writes SNGL -- `md:`, `openapi:` -- transitively: its own source,
// split across directories or generated for it. A `sngl:` import is a library
// and is not one of these -- what it declares is the target's to provide --
// and nor is a scheme's native package, whose declarations are the host's.
func userPackages(pkg *ir.Package) []*ir.Package {
	var out []*ir.Package
	seen := map[*ir.Package]bool{pkg: true}
	var walk func(p *ir.Package)
	walk = func(p *ir.Package) {
		for _, imp := range p.Imports {
			if imp == nil || imp.Pkg == nil || seen[imp.Pkg] {
				continue
			}
			if scheme, _ := imports.ParseScheme(imp.Path); scheme == "sngl" || imp.Native != nil {
				continue
			}
			seen[imp.Pkg] = true
			out = append(out, imp.Pkg)
			walk(imp.Pkg)
		}
	}
	walk(pkg)
	return out
}

// reachableForeignFuncs collects, in first-seen order, every function this
// build calls that the package does not already list: a method on an imported
// struct, a helper it calls in turn. An intrinsic or a foreign declaration is
// the target's to provide and is left alone, as is a signature with no body.
func reachableForeignFuncs(pkg *ir.Package) []*ir.Func {
	have := make(map[*ir.Func]bool, len(pkg.Funcs))
	for _, f := range pkg.Funcs {
		have[f] = true
	}
	for _, c := range pkg.Components {
		for _, f := range c.Funcs {
			have[f] = true
		}
	}
	// Only the program's own packages. A library's function is the target's to
	// implement or the inliner's to substitute, never this package's to emit.
	mine := map[*ir.Func]bool{}
	for _, p := range userPackages(pkg) {
		for _, f := range p.Funcs {
			mine[f] = true
		}
		for _, c := range p.Components {
			for _, f := range c.Funcs {
				mine[f] = true
			}
		}
	}
	var out []*ir.Func
	var visit func(fn *ir.Func)
	walk := func(stmts []ir.Stmt) {
		newExprWalker(func(e ir.Expr) ir.Expr {
			switch x := e.(type) {
			case *ir.Call:
				visit(x.Func.In(pkg))
			case *ir.StructLit:
				visit(ir.ReleaseOf(pkg, x.Type))
			case *ir.Ident:
				// Held as a value -- handed to a func-typed prop, stored in a
				// record -- a function is as much the program's as one it
				// calls, and nothing else would declare it.
				if fn, ok := x.Sym.In(pkg).(*ir.Func); ok {
					visit(fn)
				}
			}
			return e
		}).stmts(stmts)
	}
	visit = func(fn *ir.Func) {
		if fn == nil || have[fn] || !mine[fn] || fn.Intrinsic != "" || fn.Foreign.Name != "" || len(fn.Block) == 0 && !ir.WroteBody(fn) && !ir.IsRelease(fn) {
			return
		}
		have[fn] = true
		out = append(out, fn)
		walk(fn.Block)
		// Lowering releases what the program allocates, so an owned type's
		// release is called as surely as the function that made the value.
		visit(ir.ReleaseOf(pkg, fn.Return))
	}
	for _, c := range pkg.Components {
		walk(c.Stmts)
		for _, f := range c.Funcs {
			walk(f.Block)
		}
	}
	for _, f := range pkg.Funcs {
		walk(f.Block)
	}
	walk(pkg.Body)
	return out
}

// overrideNeedsDeclFor reports whether c's platform extension body for the
// platform being built needs c on the lowered list.
//
// Asked while judging whether a component with no body yet is a primitive.
// This runs before passPlatformExtensionBody, so an overridden stdlib
// component still looks bodiless -- and one that could survive inlining needs
// its declaration on the list, because that is what gets a body lowered and
// what the factory emitter reads.
//
// State, or a context read, and not merely an override: a stateless override
// always inlines into its caller, and widening every overridden component in
// lowers bodies nothing renders. A read counts because passContext rewrites
// reads only in listed components, and one it missed panicked the emitter; so
// does a provider, which it splices out of the same bodies.
func overrideNeedsDeclFor(pkg *ir.Package, c *ir.Component, platform string) bool {
	if c == nil || platform == "" || c.PlatformOverrides == nil {
		return false
	}
	ov, ok := c.PlatformOverrides[platform]
	if !ok {
		return false
	}
	if len(ov.Vars) > 0 {
		return true
	}
	return usesContext(ov.Stmts)
}

func usesContext(stmts []ir.Stmt) bool {
	found := false
	_ = ir.Walk(stmts, func(n ir.Node) error {
		switch n.(type) {
		case *ir.ContextRead, *ir.ContextProvider:
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// reachableForeignComponents collects, in first-seen order, every component an
// imported package declares that this build actually renders: reached from a
// declared component's or window's body through a NodeInst, transitively.
func reachableForeignComponents(pkg *ir.Package, local map[*ir.Component]bool, platform string) []*ir.Component {
	// seen says of each component met whether it was only met under an
	// override that joins no list.
	seen := map[*ir.Component]bool{}
	listed := map[*ir.Component]bool{}
	var out []*ir.Component
	var walk func(stmts []ir.Stmt, under bool)
	var walkComp func(c *ir.Component, under bool)
	visit := func(c *ir.Component, under bool) {
		if c == nil || local[c] {
			return
		}
		if was, met := seen[c]; met && (under || !was) {
			return
		}
		// A declaration with nothing in it is a primitive -- a stdlib widget,
		// a platform element -- and the backend that draws it needs no
		// lowered body. Only a component someone wrote is widened in.
		//
		// "Nothing in it" has to count the override this build is about to
		// swap in: this runs before passPlatformExtensionBody, so a stdlib
		// component whose body comes from `sngl:platform/<name>` still looks
		// bodiless here. Judged so, it never joined the list, so a node of it
		// that survived inlining had no declaration for a backend to emit --
		// html called `__cf_timer(...)`, a factory nothing defined.
		//
		// An override that needs no declaration is still walked: ui.window's
		// reads no context itself, and the ui.iconButton it draws an action
		// with does. What it draws that needs none either is inlined with it.
		seen[c] = under
		needs := len(c.Vars) > 0 || len(c.Funcs) > 0 || overrideNeedsDeclFor(pkg, c, platform)
		if !needs && len(c.Stmts) > 0 {
			needs = !under || usesContext(c.Stmts)
		}
		if needs && !listed[c] {
			listed[c] = true
			out = append(out, c)
		}
		walkComp(c, !needs)
	}
	// A component's body, and the body this build's target will swap in for
	// it: the swap is later (passPlatformExtensionBody), so a program's
	// bodyless `dial` overridden for android looked empty, the `ui.button` its
	// override renders never joined the list, and passContext left that
	// button's flexShare read for InlinePure to splice into the view -- a
	// panic in Kotlin's emitter (testdata/trigger_writes_through_this.txtar,
	// android/go).
	walkComp = func(c *ir.Component, under bool) {
		walk(c.Stmts, under)
		for _, f := range c.Funcs {
			walk(f.Block, under)
		}
		if ov, ok := c.PlatformOverrides[platform]; ok && platform != "" {
			walk(ov.Stmts, under)
			for _, f := range ov.Funcs {
				walk(f.Block, under)
			}
		}
	}
	walk = func(stmts []ir.Stmt, under bool) {
		for _, s := range stmts {
			switch n := s.(type) {
			case *ir.NodeInst:
				visit(n.Component.In(pkg), under)
				walk(n.Children, under)
				for h := range n.Handlers() {
					walk(h.Func().Block, under)
				}
				for _, name := range ir.SlotNames(n.Slots) {
					walk(n.Slots[name].Body, under)
				}
			case *ir.ErrorBoundary:
				if n.Handler != nil {
					walk(n.Handler.Block, under)
				}
				for _, b := range ir.ViewBlocks(n) {
					walk(*b, under)
				}
			default:
				// An `if`, a `for`, a provider, a slot insertion: what each
				// holds, fallbacks and entries' populations included.
				for _, b := range ir.ViewBlocks(n) {
					walk(*b, under)
				}
			}
		}
	}
	for _, c := range pkg.Components {
		walkComp(c, false)
	}
	walk(pkg.Body, false)
	return out
}

// PassNames returns the ordered list of pass names. Used for help text and
// error messages.
func PassNames() []string {
	names := make([]string, len(passes))
	for i, p := range passes {
		names[i] = p.name
	}
	return names
}

// EnabledPasses returns the ordered list of pass names that would run for
// the given capabilities. Used by `dump lowered --list`.
func EnabledPasses(feats Features) []string {
	var out []string
	for _, p := range passes {
		if p.enabled(feats) {
			out = append(out, p.name)
		}
	}
	return out
}
