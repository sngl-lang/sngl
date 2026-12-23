package lower

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ir"
)

// passContext lowers context declarations into hidden state. Runs when
// either Features.StructComponents or Features.StdlibContextParam is set; today
// both flags co-trigger the full lowering, but they exist independently
// so a future split can run the component-side and stdlib-side rewrites
// in isolation.
//
// For COMPONENTS in Reach(ctx) (StructComponents path): a synthesized
// *ir.Var named __ctx_<name> is appended to comp.Vars with Init =
// ctx.Default. Reads inside the component's body and vars
// are rewritten to *ir.Ident with Sym = that *ir.Var, so the value
// reads as Model state. When a parent component instantiates a child
// under a provider, the parent threads __ctx_<name>=<value> as a
// NodeInst Prop arg. An inlined body reads that value in place of the
// var (providedContextVars), which is what lets a provider reading
// state update its readers; a value unsafe to read twice seeds the var
// instead. A component built at run time takes it as a prop
// (contextProps).
//
// For FUNCTIONS in Reach(ctx) -- the program's own, a component's methods,
// and the library wrappers such as i18n.tr: a *ir.Param is appended to
// fn.Params, and every call is threaded with the value active where it is
// written, so a function reads the provider its caller runs under.
//
// It must run BEFORE passInlinePure (provider rewrite assumes
// un-inlined component boundaries) and BEFORE passReactivity
// (synthesized props must be visible as reactive deps).
var passContext = pass{
	name:    "Context",
	enabled: func(c Features) bool { return c.StructComponents || c.StdlibContextParam },
	apply:   applyNoContext,
}

// applyNoContext is the entry point for the NoContext lowering pass.
//
// Algorithm:
//  1. Compute per-context reachability over the call graph for both
//     components and funcs.
//  2. Add a synthesized __ctx_<name> prop/param to every component or
//     func in Reach(ctx).
//  3. Rewrite *ir.ContextRead{Ref: ctx} inside those bodies into reads of
//     the corresponding hidden prop/param (as *ir.Ident with *ir.Param Sym).
//  4. Rewrite *ir.ContextProvider nodes: splice out the provider, thread
//     __ctx_<name>=value as an extra Arg onto every reachable NodeInst /
//     Call inside.
//  5. Seed window roots with ctx.Default so consumers without an enclosing
//     provider receive the default value.
//  6. Clear pkg.Contexts (no longer needed by codegen).
func applyNoContext(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	if len(pkg.Contexts) == 0 {
		return nil
	}

	// Collect all funcs reachable from user code that have a SNGL body —
	// includes stdlib wrappers (e.g. i18n.tr, i18n.numberInt) which live
	// outside pkg.Funcs but are referenced from user code via Call.Func
	// pointers. NoContext mutates these in place so ContextRead nodes
	// inside their bodies get rewritten to hidden-param reads and the
	// optimizer's inlineCall can splice them at call sites.
	extra := collectReachableExternalFuncs(pkg)

	reach := computeReachability(pkg, extra)
	addHiddenParams(pkg, reach, extra)
	hiddenParams := buildHiddenParamIndex(pkg, reach, extra)
	lowerProviders(pkg, reach, extra, hiddenParams)
	rewriteReads(pkg, reach, extra, hiddenParams)
	bindClosureContexts(pkg, hiddenParams)

	pkg.Contexts = nil
	return reportSurvivingReads(pkg)
}

// reportSurvivingReads fails the build if a *ir.ContextRead outlived the pass.
// No backend has a case for one, and every backend that prints an expression
// prints it as the bare context name — so what a leak produced was host source
// naming an identifier nothing declares, blamed on the host compiler rather
// than on this pass. The pass's own postcondition, stated where it can be
// checked.
func reportSurvivingReads(pkg *ir.Package) error {
	var err error
	_ = ir.Walk(pkg, func(n ir.Node) error {
		r, ok := n.(*ir.ContextRead)
		if !ok || err != nil {
			return nil
		}
		name := "?"
		if r.Ref.In(pkg) != nil {
			name = r.Ref.In(pkg).Name
		}
		err = fmt.Errorf("context %q: read survived lowering with no provider or default in scope", name)
		return ir.SkipDir
	})
	return err
}

// collectReachableExternalFuncs walks the user package and returns all
// *ir.Func pointers that are referenced from user code AND have a SNGL
// body AND are not already in pkg.Funcs / pkg.Components funcs. These
// are predominantly stdlib expression-body wrappers (i18n.tr etc.).
// The walk is transitive: a stdlib wrapper that calls another stdlib
// wrapper is also collected.
func collectReachableExternalFuncs(pkg *ir.Package) []*ir.Func {
	known := map[*ir.Func]bool{}
	for _, fn := range pkg.Funcs {
		known[fn] = true
	}
	for _, comp := range pkg.Components {
		for _, fn := range comp.Funcs {
			known[fn] = true
		}
	}

	seen := map[*ir.Func]bool{}
	var queue []*ir.Func

	visit := func(fn *ir.Func) {
		if fn == nil || known[fn] || seen[fn] {
			return
		}
		if !hasBody(fn) {
			return
		}
		seen[fn] = true
		queue = append(queue, fn)
	}

	seedFrom := func(root any) {
		for _, call := range callsIn(pkg, root) {
			if call.fn != nil {
				visit(call.fn)
			}
		}
	}
	seedFromExpr := func(e ir.Expr) { seedFrom(e) }
	seedFromStmts := func(stmts []ir.Stmt) { seedFrom(stmts) }
	seedFromVar := func(v *ir.Var) {
		seedFromExpr(v.Init)
	}

	// Seed from user package: walk every place an expression or stmt can
	// host a Call — component bodies, component Vars (Init + Handlers),
	// component Funcs, component Timers, window bodies, package funcs and
	// vars. A body's calls alone miss comp.Vars / comp.Funcs because Vars
	// aren't part of Body — they hang off the Component struct directly.
	for _, comp := range pkg.Components {
		seedFromStmts(comp.Stmts)
		for _, v := range comp.Vars {
			seedFromVar(v)
		}
		for _, fn := range comp.Funcs {
			if hasBody(fn) {
				seedFromStmts(fn.Block)
			}
		}
	}
	for _, fn := range pkg.Funcs {
		if !hasBody(fn) {
			continue
		}
		seedFromStmts(fn.Block)
	}
	seedFromStmts(pkg.Body)
	for _, v := range pkg.Vars {
		seedFromVar(v)
	}

	// Transitive closure over external funcs.
	for i := 0; i < len(queue); i++ {
		fn := queue[i]
		seedFromStmts(fn.Block)
	}
	return queue
}

// --- Reachability ---

// Reachable records, for each Context, the set of Components and Funcs that
// transitively read that context (without an intervening provider shadowing
// it).
type Reachable struct {
	Components map[*ir.Context]map[*ir.Component]bool
	Funcs      map[*ir.Context]map[*ir.Func]bool
}

// callEdge records one call site inside a caller's body, together with the
// scope it stands under within that body: a context the scope binds is
// shadowed there by an enclosing provider. Exactly one of comp / fn is non-nil.
type callEdge struct {
	comp  *ir.Component
	fn    *ir.Func
	scope ir.DynScope
}

// hasBody reports whether a func has a body that NoContext should walk. A
// native import has none, and an intrinsic keeps one only when it says the
// body computes the right answer — which the i18n entry points do, and their
// bodies read the active locale, so the hidden parameter has to reach them.
//
// A #[foreign] mark is not an import: the backend emits the marked
// declaration, so its body is walked. Skipped, it keeps an ir.ContextRead that
// no emitter has a case for.
func hasBody(f *ir.Func) bool {
	if f == nil {
		return false
	}
	if !f.Foreign.Marked && (f.Foreign.Name != "" || f.Foreign.Path != "") {
		return false
	}
	return len(f.Block) > 0
}

// contextFuncs is every function whose body passContext threads a context
// into as a hidden parameter: the package's own, each component's methods, and
// the library wrappers the program reaches. A test function is not one -- the
// harness calls it with the parameters it declares, so it is a root the way a
// window is.
func contextFuncs(pkg *ir.Package, extraFuncs []*ir.Func) []*ir.Func {
	var out []*ir.Func
	add := func(fn *ir.Func) {
		if hasBody(fn) && !fn.IsTest {
			out = append(out, fn)
		}
	}
	for _, fn := range pkg.Funcs {
		add(fn)
	}
	for _, comp := range pkg.Components {
		for _, fn := range comp.Funcs {
			add(fn)
		}
	}
	for _, fn := range extraFuncs {
		add(fn)
	}
	return out
}

// computeReachability returns, for each Context, the sets of Components and
// Funcs that transitively read that context (without an intervening provider
// shadowing it). extraFuncs are external (stdlib) funcs with bodies that are
// reachable from user code and should participate in reachability propagation.
//
// A component's surface is its body and its vars. Its methods are funcs in
// their own right: one called under a provider in the body reads that
// provider's value, not the one the component was entered with.
func computeReachability(pkg *ir.Package, extraFuncs []*ir.Func) Reachable {
	reach := Reachable{
		Components: make(map[*ir.Context]map[*ir.Component]bool, len(pkg.Contexts)),
		Funcs:      make(map[*ir.Context]map[*ir.Func]bool, len(pkg.Contexts)),
	}
	for _, ctx := range pkg.Contexts {
		reach.Components[ctx] = make(map[*ir.Component]bool)
		reach.Funcs[ctx] = make(map[*ir.Func]bool)
	}
	funcs := contextFuncs(pkg, extraFuncs)

	for _, fn := range funcs {
		for ctx := range directContextReads(pkg, fn.Block) {
			reach.Funcs[ctx][fn] = true
		}
	}
	// Each caller's edges are read once; the fixpoint below goes over them
	// until nothing changes.
	compCalls := make([][]callEdge, len(pkg.Components))
	for i, comp := range pkg.Components {
		compCalls[i] = callsIn(pkg, comp.Stmts)
		for _, v := range comp.Vars {
			compCalls[i] = append(compCalls[i], callsIn(pkg, v.Init)...)
		}
	}
	funcCalls := make([][]callEdge, len(funcs))
	for i, fn := range funcs {
		funcCalls[i] = callsIn(pkg, fn.Block)
	}
	for _, comp := range pkg.Components {
		out := map[*ir.Context]bool{}
		collectContextReads(pkg, comp.Stmts, out)
		for _, v := range comp.Vars {
			collectContextReads(pkg, v.Init, out)
		}
		for ctx := range out {
			reach.Components[ctx][comp] = true
		}
	}

	reaches := func(call callEdge, ctx *ir.Context) bool {
		if call.scope.Binds(ctx) {
			return false
		}
		return (call.fn != nil && reach.Funcs[ctx][call.fn]) ||
			(call.comp != nil && reach.Components[ctx][call.comp])
	}
	for changed := true; changed; {
		changed = false
		for i, caller := range pkg.Components {
			for _, call := range compCalls[i] {
				for _, ctx := range pkg.Contexts {
					if !reach.Components[ctx][caller] && reaches(call, ctx) {
						reach.Components[ctx][caller] = true
						changed = true
					}
				}
			}
		}
		for i, caller := range funcs {
			for _, call := range funcCalls[i] {
				for _, ctx := range pkg.Contexts {
					if !reach.Funcs[ctx][caller] && reaches(call, ctx) {
						reach.Funcs[ctx][caller] = true
						changed = true
					}
				}
			}
		}
	}
	return reach
}

// directContextReads returns the set of contexts read directly in stmts: not
// counting reads reached through a call, which the fixpoint in
// computeReachability propagates, and not counting reads under a provider for
// the same context, which that provider answers rather than the scope being
// scanned.
func directContextReads(pkg *ir.Package, stmts []ir.Stmt) map[*ir.Context]bool {
	out := map[*ir.Context]bool{}
	collectContextReads(pkg, stmts, out)
	return out
}

// collectContextReads walks root -- a []ir.Stmt, a single statement or an
// expression -- adding every context read directly under it to out.
//
// The walk is ir.WalkScoped from a scope binding nothing, so a read a provider
// beneath root answers is told from one the scope being scanned answers by
// asking the scope -- a provider's value stands outside what it binds, and a
// read of another context under it is still the scope's. This pass used to
// carry its own copy of the traversal and then its own provider rule, and each
// lost a read: in a named slot's population, in an errorBoundary's @error
// handler, and of one context under another's provider, which pruned the
// whole subtree. The component holding it was never marked as a reader and
// the read survived the pass to reach codegen as a bare *ir.ContextRead
// (testdata/context_read_under_other_provider.txtar).
func collectContextReads(pkg *ir.Package, root any, out map[*ir.Context]bool) {
	// The callback never returns a real error, so neither does this.
	_ = ir.WalkScoped(root, ir.DynScope{}, func(n ir.Node, s ir.DynScope) error {
		if x, ok := n.(*ir.ContextRead); ok && !s.Binds(x.Ref.In(pkg)) {
			out[x.Ref.In(pkg)] = true
		}
		return nil
	})
}

// callsIn collects every call edge reachable from root -- a component
// instantiation or a function call -- each tagged with the scope it stands
// under within root, which says which contexts a provider already answers
// there. The scope binds nothing at root and has no slot table, so content
// written into a slot is the caller's: a provider the callee wraps the slot in
// is answered where the content's hidden arguments are threaded, not here.
func callsIn(pkg *ir.Package, root any) []callEdge {
	var calls []callEdge
	_ = ir.WalkScoped(root, ir.DynScope{}, func(n ir.Node, s ir.DynScope) error {
		switch x := n.(type) {
		case *ir.NodeInst:
			if x.Component.In(pkg) != nil {
				calls = append(calls, callEdge{comp: x.Component.In(pkg), scope: s})
			}
		case *ir.Call:
			if x.Func.In(pkg) != nil {
				calls = append(calls, callEdge{fn: x.Func.In(pkg), scope: s})
			}
		case *ir.Closure:
			calls = append(calls, callEdge{fn: x.Func.In(pkg), scope: s})
		case *ir.Ident:
			// A function taken as a value is bound where it is taken
			// (funcValueUnder), so the scope taking it reads what it reads:
			// `fetch=lookup` under a provider passes the provider's value.
			if fn, ok := x.Sym.In(pkg).(*ir.Func); ok {
				calls = append(calls, callEdge{fn: fn, scope: s})
			}
		}
		return nil
	})
	return calls
}

// --- Hidden params ---

// contextNames is what each context's hidden var and params are named: its own
// name after a prefix, and a number after that where two packages declare one
// alike, as sngl:http and sngl:dialog do `answer`.
func contextNames(pkg *ir.Package) map[*ir.Context]string {
	out, seen := map[*ir.Context]string{}, map[string]int{}
	for _, ctx := range pkg.Contexts {
		name := ctx.Name
		if seen[ctx.Name]++; seen[ctx.Name] > 1 {
			name += "_" + strconv.Itoa(seen[ctx.Name])
		}
		out[ctx] = name
	}
	return out
}

// addHiddenParams adds a synthesized __ctx_<name> Var to every component in
// Reach(ctx), initialized to ctx.Default, and a __ctx_<name> Param to every
// func in it. A func takes the value as a parameter rather than reading its
// owner's var because its caller is what says which provider it runs under:
// the same func called inside and outside `depth(5) { … }` reads two values.
func addHiddenParams(pkg *ir.Package, reach Reachable, extraFuncs []*ir.Func) {
	funcs, names := contextFuncs(pkg, extraFuncs), contextNames(pkg)
	for _, ctx := range pkg.Contexts {
		paramName := contextVarPrefix + names[ctx]
		for _, comp := range pkg.Components {
			if !reach.Components[ctx][comp] || hasComponentVar(comp, paramName) {
				continue
			}
			// Prepended so it initializes before a var whose Init reads it
			// (`var greeting = $"Login"` reads __ctx_locale).
			hidden := &ir.Var{
				Name:        paramName,
				Type:        ctx.Typ,
				Init:        ctx.Default,
				Synthesized: true,
				Provided:    true,
			}
			comp.Vars = append([]*ir.Var{hidden}, comp.Vars...)
		}
		for _, fn := range funcs {
			if !reach.Funcs[ctx][fn] || hasFuncParam(fn, paramName) {
				continue
			}
			fn.Params = append(fn.Params, &ir.Param{Name: paramName, Type: ctx.Typ, Context: ctx})
		}
	}
}

// hiddenParamIndex maps each hidden context symbol back to the actual
// declaration node that owns it. For funcs in Reach(ctx) the symbol is the
// *ir.Param appended to fn.Params; for components in Reach(ctx) it's the
// *ir.Var appended to comp.Vars. Storing the actual pointers is
// load-bearing: the optimizer's substituteParams keys on *ir.Param pointer
// identity for funcs, and reactivity/inlining pass-throughs key on the
// *ir.Var pointer for components.
type hiddenParamIndex struct {
	funcs map[*ir.Func]map[*ir.Context]*ir.Param
	comps map[*ir.Component]map[*ir.Context]*ir.Var
}

func buildHiddenParamIndex(pkg *ir.Package, reach Reachable, extraFuncs []*ir.Func) hiddenParamIndex {
	names := contextNames(pkg)
	idx := hiddenParamIndex{
		funcs: map[*ir.Func]map[*ir.Context]*ir.Param{},
		comps: map[*ir.Component]map[*ir.Context]*ir.Var{},
	}
	for _, fn := range contextFuncs(pkg, extraFuncs) {
		for _, ctx := range pkg.Contexts {
			if !reach.Funcs[ctx][fn] {
				continue
			}
			for _, p := range fn.Params {
				if p.Name == contextVarPrefix+names[ctx] {
					if idx.funcs[fn] == nil {
						idx.funcs[fn] = map[*ir.Context]*ir.Param{}
					}
					idx.funcs[fn][ctx] = p
					break
				}
			}
		}
	}
	for _, comp := range pkg.Components {
		for _, ctx := range pkg.Contexts {
			if !reach.Components[ctx][comp] {
				continue
			}
			for _, v := range comp.Vars {
				if v.Name == contextVarPrefix+names[ctx] {
					if idx.comps[comp] == nil {
						idx.comps[comp] = map[*ir.Context]*ir.Var{}
					}
					idx.comps[comp][ctx] = v
					break
				}
			}
		}
	}
	return idx
}

func (idx hiddenParamIndex) get(fn *ir.Func, ctx *ir.Context) *ir.Param {
	if m := idx.funcs[fn]; m != nil {
		return m[ctx]
	}
	return nil
}

func (idx hiddenParamIndex) getComp(comp *ir.Component, ctx *ir.Context) *ir.Var {
	if m := idx.comps[comp]; m != nil {
		return m[ctx]
	}
	return nil
}

func hasComponentVar(comp *ir.Component, name string) bool {
	for _, v := range comp.Vars {
		if v.Name == name {
			return true
		}
	}
	return false
}

func hasFuncParam(fn *ir.Func, name string) bool {
	for _, p := range fn.Params {
		if p.Name == name {
			return true
		}
	}
	return false
}

func hiddenIdent(sym ir.Symbol, name string, typ *ir.Type) *ir.Ident {
	return &ir.Ident{Name: name, Type: typ, Sym: ir.RefTo(sym), Synthesized: true}
}

// --- Read rewriting ---

// rewriteReads replaces every *ir.ContextRead{Ref: ctx} left in a component or
// func in Reach(ctx) with a read of its hidden var or param. The reads under a
// provider were answered by lowerProviders already; these are the ones the
// scope's entry answers.
func rewriteReads(pkg *ir.Package, reach Reachable, extraFuncs []*ir.Func, hidden hiddenParamIndex) {
	for _, ctx := range pkg.Contexts {
		readsOf := func(ident func() ir.Expr) *exprWalker {
			return newExprWalker(func(e ir.Expr) ir.Expr {
				if cr, ok := e.(*ir.ContextRead); ok && cr.Ref.In(pkg) == ctx {
					return ident()
				}
				return e
			})
		}
		for _, comp := range pkg.Components {
			varSym := hidden.getComp(comp, ctx)
			if !reach.Components[ctx][comp] || varSym == nil {
				continue
			}
			w := readsOf(func() ir.Expr { return hiddenIdent(varSym, varSym.Name, varSym.Type) })
			comp.Stmts = w.stmts(comp.Stmts)
			for _, v := range comp.Vars {
				if v == varSym {
					continue
				}
				v.Init = w.expr(v.Init)
			}
		}
		for _, fn := range contextFuncs(pkg, extraFuncs) {
			paramSym := hidden.get(fn, ctx)
			if !reach.Funcs[ctx][fn] || paramSym == nil {
				continue
			}
			w := readsOf(func() ir.Expr { return hiddenIdent(paramSym, paramSym.Name, paramSym.Type) })
			fn.Block = w.stmts(fn.Block)
		}
	}
}

// --- Provider lowering + root defaults ---

// provLower is what the lowering needs to answer a call site, held together
// rather than passed as three parameters: the reachability sets, the hidden
// bindings, and the contexts in declaration order. What each context holds at a
// point is the scoped walk's (ir.DynScope), slot environments included.
type provLower struct {
	reach  Reachable
	hidden hiddenParamIndex
	order  []*ir.Context
	names  map[*ir.Context]string
}

// lowerProviders rewrites ContextProvider nodes to plain children, threading
// the context value as a hidden arg onto every reachable NodeInst (component
// call) and Call (func call) inside. Window roots are seeded with ctx.Default
// for each context. Func bodies thread the value of their __ctx_<name>
// param down to any Reach-callees they themselves invoke.
func lowerProviders(pkg *ir.Package, reach Reachable, extraFuncs []*ir.Func, hidden hiddenParamIndex) {
	pc := &provLower{
		reach:  reach,
		hidden: hidden,
		order:  pkg.Contexts,
		names:  contextNames(pkg),
	}
	// Made before the first body is lowered: its slot table is read long after,
	// and this walk splices every provider out of the body it was written in.
	root := ir.RootDynScope(pkg)
	// A root binds every context to its default.
	defaults := root
	for _, ctx := range pkg.Contexts {
		defaults = defaults.Bind(ctx, ctx.Default)
	}

	// The package body is a root the same way a window is.
	pkg.Body = lowerInStmts(pkg, pkg.Body, defaults, pc)
	pkg.Body, pkg.Vars = promoteLocalVarsToVars(pkg.Body, pkg.Vars)
	// Top-level pkg.Vars: also rooted, seed with defaults.
	for _, v := range pkg.Vars {
		v.Init = lowerInExpr(pkg, v.Init, defaults, pc)
	}

	// For component bodies: the active value for each ctx is a read of
	// the component's hidden Var. The Var's Init is ctx.Default; when a
	// parent instantiates this component under a provider, the inliner /
	// codegen overrides Init with the parent-supplied arg, so reads from
	// the field see the threaded value.
	for _, comp := range pkg.Components {
		entry := hiddenScope(root, pkg, hidden, comp, nil)
		comp.Stmts = lowerInStmts(pkg, comp.Stmts, entry, pc)
		// Any LocalVar (`var x = ...` originating from inside a provider
		// block, now spliced up to component-body level by the provider
		// unwrap above) is promoted to a component-level *ir.Var so
		// codegen treats it as Model state instead of leaving it as a
		// dangling block-local in a context where there is no enclosing
		// function body.
		comp.Stmts, comp.Vars = promoteLocalVarsToVars(comp.Stmts, comp.Vars)
		for _, v := range comp.Vars {
			v.Init = lowerInExpr(pkg, v.Init, entry, pc)
		}
	}

	for _, fn := range contextFuncs(pkg, extraFuncs) {
		fn.Block = lowerInStmts(pkg, fn.Block, hiddenScope(root, pkg, hidden, nil, fn), pc)
	}
	for _, fn := range pkg.Funcs {
		if fn.IsTest && hasBody(fn) {
			fn.Block = lowerInStmts(pkg, fn.Block, defaults, pc)
		}
	}
}

// promoteLocalVarsToVars converts every top-level *ir.LocalVar in stmts to a
// *ir.Var, appends it to vars, and returns stmts without those LocalVars. Used
// after provider-unwrap to lift `var` declarations that were originally
// block-scoped inside a `name(value) { ... }` provider up to the enclosing
// component or window's Vars slice, where codegen treats them as ordinary
// state declarations. Only top-level LocalVars are promoted; LocalVars nested
// inside If/For/etc. remain block-scoped.
//
// The Var promoted is the one the local already bound, not a copy of it.
// Everything downstream that asks whether a name is state keys on the *ir.Var
// pointer -- the dependency tracker, the reactive bindings -- and an Ident in
// the body still resolves to lv.Sym. Minting a second Var here left those
// Idents pointing at a symbol no longer in any state set, so the value was a
// model field that nothing appeared to read.
func promoteLocalVarsToVars(stmts []ir.Stmt, vars []*ir.Var) ([]ir.Stmt, []*ir.Var) {
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		lv, ok := s.(*ir.LocalVar)
		if !ok {
			out = append(out, s)
			continue
		}
		v := lv.Sym
		if v == nil {
			v = &ir.Var{AST: lv.AST, Name: lv.Name}
		}
		// The statement carries the initializer and the resolved type; the
		// symbol carries only the binding.
		if v.Init == nil {
			v.Init = lv.Init
		}
		if v.Type == nil {
			v.Type = lv.Type
		}
		vars = append(vars, v)
	}
	return out, vars
}

// hiddenScope is root with, at the entry of a component or func body, each
// context the scope is in Reach for bound to a read of its hidden var or param.
// Exactly one of comp / fn is non-nil. For funcs the Ident's Sym is the
// *ir.Param on fn.Params, which is what substituteParams keys on.
func hiddenScope(root ir.DynScope, pkg *ir.Package, hidden hiddenParamIndex, comp *ir.Component, fn *ir.Func) ir.DynScope {
	out := root
	for _, ctx := range pkg.Contexts {
		if comp != nil {
			if v := hidden.getComp(comp, ctx); v != nil {
				out = out.Bind(ctx, hiddenIdent(v, v.Name, v.Type))
			}
		}
		if fn != nil {
			if p := hidden.get(fn, ctx); p != nil {
				out = out.Bind(ctx, hiddenIdent(p, p.Name, p.Type))
			}
		}
	}
	return out
}

// lowerInStmts lowers the context reads and calls in stmts under s, and
// splices every provider out into the block it stood in. What each context
// holds at a point -- a provider's value, a slot's, a test's override -- is the
// scoped walk's to say; a component call is handed the hidden arguments of the
// contexts its body reaches, and a func call those of its callee.
func lowerInStmts(pkg *ir.Package, stmts []ir.Stmt, s ir.DynScope, pc *provLower) []ir.Stmt {
	l := contextLowerer{pkg: pkg, pc: pc}
	if err := ir.RewriteScoped(stmts, s, l.visit); err != nil {
		panic(err)
	}
	return spliceProviders(stmts)
}

// lowerInExpr is lowerInStmts for one expression, returning what it became.
func lowerInExpr(pkg *ir.Package, e ir.Expr, s ir.DynScope, pc *provLower) ir.Expr {
	if e == nil {
		return nil
	}
	l := contextLowerer{pkg: pkg, pc: pc}
	e, err := ir.RewriteExprScoped(e, s, l.visit)
	if err != nil {
		panic(err)
	}
	return e
}

// contextLowerer is one ir.RewriteScoped over a root. The walk says what each
// context holds where; what turns on that -- a read, a call that takes the
// values, a function taken as a value -- is answered here.
type contextLowerer struct {
	// pkg is the package the pass runs over, which references are read under.
	pkg *ir.Package

	pc *provLower
	// bareCallee is the callee of the call being visited, where it names the
	// function the call invokes: a call is not a function value taken, and
	// funcValueUnder must leave it alone.
	bareCallee ir.Expr
}

func (l *contextLowerer) visit(n ir.Node, s ir.DynScope) (ir.Node, error) {
	switch x := n.(type) {
	case *ir.NodeInst:
		// The hidden arguments of the contexts the component's body reaches,
		// from the caller's scope: props and handlers are the caller's own,
		// and only what the callee renders stands under the callee's
		// providers (the walk's slot binder).
		if x.Component.In(l.pkg) != nil {
			// By name: the order is the props' order, which is output.
			for _, ctx := range sortedContexts(s.Bound()) {
				if !l.pc.reach.Components[ctx][x.Component.In(l.pkg)] {
					continue
				}
				paramName := contextVarPrefix + l.pc.names[ctx]
				// A copy per call: passSlotChildInstances repoints a read it
				// lifts in place, and one node shared by two lifted bodies
				// left the second reading the first's prop.
				if !hasArgNamed(x.Props, paramName) {
					v, _, _ := s.Lookup(ctx)
					x.Props = append(x.Props, ir.Arg{Name: paramName, Value: ir.CloneExprSharingDecls(v)})
				}
			}
		}

	case *ir.CallStmt:
		// A test body's override: the walk binds it over what follows. The
		// argument naming the context becomes the name, since a read would
		// outlive the pass and a test lowering needs only which context it was.
		if i, ctx := ir.SetContextArg(l.pkg, x.Call); ctx != nil {
			x.Call.Args[i].Value = &ir.Literal{Type: ir.TypString, Value: l.pc.names[ctx]}
		}

	case *ir.Call:
		lowerCallInPlace(l.pkg, x, s, l.pc)
		if calledFunc(l.pkg, x) != x.Func.In(l.pkg) {
			l.bareCallee = x.Callee
		}

	case *ir.ContextRead:
		// Inside a provider, the provider's value; at a scope's entry, its
		// hidden var or param. One with no value here is left for codegen to
		// refuse.
		if val, _, ok := s.Lookup(x.Ref.In(l.pkg)); ok {
			return ir.CloneExprSharingDecls(val), ir.SkipDir
		}

	case *ir.Ident:
		if fn, ok := x.Sym.In(l.pkg).(*ir.Func); ok && ir.Expr(x) != l.bareCallee && len(l.pc.hidden.funcs[fn]) > 0 && (!fn.IsMethod() || methodOfComponent(l.pkg, fn)) {
			return funcValueUnder(l.pkg, x, fn, s, l.pc), ir.SkipDir
		}

	case *ir.Closure:
		closureUnder(l.pkg, x, s, l.pc)
	}
	return n, nil
}

// closureUnder binds what a lambda NoLambda lifted reads of each context
// where the closure is made, as funcValueUnder does for a function taken as
// a value: into the closure's state, beside what it captured. A hidden
// parameter would be one its thunk, which hands it only the lambda's own
// arguments, never passes (bindClosureContexts takes it back off).
func closureUnder(pkg *ir.Package, x *ir.Closure, s ir.DynScope, pc *provLower) {
	hidden := pc.hidden.funcs[x.Func.In(pkg)]
	if len(hidden) == 0 || x.State == nil || len(x.Func.In(pkg).Params) == 0 {
		return
	}
	sd, _ := x.Func.In(pkg).Params[0].Type.Decl.In(pkg).(*ir.StructDef)
	if sd == nil {
		return
	}
	for _, ctx := range pc.order {
		p := hidden[ctx]
		if p == nil || slices.ContainsFunc(x.State.Fields, func(f ir.FieldInit) bool { return f.Name == p.Name }) {
			continue
		}
		if !slices.ContainsFunc(sd.Fields, func(f *ir.StructField) bool { return f.Name == p.Name }) {
			sd.Fields = append(sd.Fields, &ir.StructField{Name: p.Name, Type: p.Type})
		}
		val, _ := s.Value(ctx)
		x.State.Fields = append(x.State.Fields, ir.FieldInit{Name: p.Name, Value: ir.CloneExprSharingDecls(val)})
	}
}

// bindClosureContexts has each lifted lambda read a context from its state,
// where closureUnder bound it, in place of the hidden parameter
// addHiddenParams gave it.
func bindClosureContexts(pkg *ir.Package, hidden hiddenParamIndex) {
	_ = ir.Walk(pkg, func(n ir.Node) error {
		x, ok := n.(*ir.Closure)
		if !ok || len(hidden.funcs[x.Func.In(pkg)]) == 0 || len(x.Func.In(pkg).Params) == 0 {
			return nil
		}
		fn := x.Func.In(pkg)
		state := fn.Params[0]
		bound := map[ir.Symbol]bool{}
		for _, p := range hidden.funcs[fn] {
			bound[p] = true
		}
		fn.Params = slices.DeleteFunc(fn.Params, func(p *ir.Param) bool { return bound[p] })
		return ir.RewriteExprs(fn, func(e ir.Expr) (ir.Expr, error) {
			id, ok := e.(*ir.Ident)
			if !ok || !bound[id.Sym.In(pkg)] {
				return e, nil
			}
			return &ir.Select{Operand: &ir.Ident{Name: state.Name, Type: state.Type, Sym: ir.SymRef(state)}, Field: id.Name, Type: id.Type}, nil
		})
	})
}

// spliceProviders replaces each provider under stmts, in whatever block it
// stands -- a view's, a handler's -- with its children, which the walk lowered
// under its value.
func spliceProviders(stmts []ir.Stmt) []ir.Stmt {
	return ir.RewriteBlocks(stmts, func(block []ir.Stmt) []ir.Stmt {
		if !slices.ContainsFunc(block, func(s ir.Stmt) bool { _, ok := s.(*ir.ContextProvider); return ok }) {
			return block
		}
		out := make([]ir.Stmt, 0, len(block))
		for _, s := range block {
			if p, ok := s.(*ir.ContextProvider); ok {
				out = append(out, p.Children...)
				continue
			}
			out = append(out, s)
		}
		return out
	})
}

// lowerCallInPlace threads hidden __ctx_<name> args onto a func call site
// for every context in Reach(callee), each the value s gives it.
func lowerCallInPlace(pkg *ir.Package, c *ir.Call, s ir.DynScope, pc *provLower) {
	fn := calledFunc(pkg, c)
	if fn == nil {
		return
	}
	hidden := pc.hidden.funcs[fn]
	for _, ctx := range pc.order {
		p := hidden[ctx]
		if p == nil || hasCallArgNamed(c.Args, p.Name) {
			continue
		}
		val, _ := s.Value(ctx)
		c.Args = append(c.Args, ir.CallArg{Name: p.Name, Value: ir.CloneExprSharingDecls(val)})
	}
}

// calledFunc is the declaration a call invokes directly: its Func, or the one
// a bare callee names, which is how the checker leaves a component method.
func calledFunc(pkg *ir.Package, c *ir.Call) *ir.Func {
	if c == nil {
		return nil
	}
	if c.Func.In(pkg) != nil {
		return c.Func.In(pkg)
	}
	if id, ok := c.Callee.(*ir.Ident); ok {
		fn, _ := id.Sym.In(pkg).(*ir.Func)
		return fn
	}
	return nil
}

// funcValueUnder is fn taken as a value under s: a lambda
// calling fn with that scope's values. A func value's caller cannot know which
// function it holds, so it has nothing to thread; the value is therefore
// bound where it is taken, the same answer a lambda written there gets.
func funcValueUnder(pkg *ir.Package, id *ir.Ident, fn *ir.Func, s ir.DynScope, pc *provLower) ir.Expr {
	hidden := map[*ir.Param]bool{}
	for _, p := range pc.hidden.funcs[fn] {
		hidden[p] = true
	}
	wrapper := &ir.Func{Return: fn.Return, Purity: fn.Purity, CanError: fn.CanError, IsAsync: fn.IsAsync}
	call := &ir.Call{Type: fn.Return, Func: ir.RefTo(fn)}
	for i, p := range fn.Params {
		if hidden[p] || i == 0 && isInstanceArg(p.Type) {
			continue
		}
		// A name of its own: the lambda stands where the function was taken,
		// and a prop of the component it is spliced into named like the
		// parameter -- an adapter's `id`, petRetrieveCall's `id` -- was read
		// in its place.
		np := &ir.Param{Name: "__ctxArg" + strconv.Itoa(i), Type: p.Type}
		wrapper.Params = append(wrapper.Params, np)
		call.Args = append(call.Args, ir.CallArg{Name: p.Name, Value: &ir.Ident{Name: np.Name, Type: np.Type, Sym: ir.SymRef(np)}})
	}
	lowerCallInPlace(pkg, call, s, pc)
	if fn.Return == nil || fn.Return.Kind == ir.TypeVoid {
		wrapper.Block = []ir.Stmt{&ir.CallStmt{Call: call}}
	} else {
		wrapper.Block = []ir.Stmt{&ir.Return{Value: call}}
	}
	return &ir.Lambda{Type: id.Type, Func: wrapper}
}

// methodOfComponent reports whether fn is a component's, whose instance a call
// leaves for passNoImplicitRecv to write.
func methodOfComponent(pkg *ir.Package, fn *ir.Func) bool {
	_, ok := fn.RecvDecl(pkg).(*ir.Component)
	return ok && fn.IsMethod()
}

// hasArgNamed reports whether props already contains a named arg with the
// given name.
func hasArgNamed(props []ir.Arg, name string) bool {
	for _, a := range props {
		if a.Name == name {
			return true
		}
	}
	return false
}

// hasCallArgNamed reports whether args already contains a named arg with
// the given name.
func hasCallArgNamed(args []ir.CallArg, name string) bool {
	for _, a := range args {
		if a.Name == name {
			return true
		}
	}
	return false
}

// providedContextVars is the hidden context vars of comp that a call site
// supplies, each with the value it supplies.
//
// A spliced body reads the supplied expression in place of the var. Hoisted
// as a var initialized from it instead, the value was copied once and never
// again, so a provider whose value reads state showed its first value
// forever. A context cannot be assigned, so nothing a substitution would
// miss writes one.
//
// Only a value that is safe to evaluate at every read (substitutable).
func providedContextVars(pkg *ir.Package, comp *ir.Component, args []ir.Arg) map[*ir.Var]ir.Expr {
	var out map[*ir.Var]ir.Expr
	for _, v := range comp.Vars {
		if !v.Synthesized || !strings.HasPrefix(v.Name, "__ctx_") {
			continue
		}
		for _, arg := range args {
			if arg.Name == v.Name && substitutable(pkg, v, arg.Value) {
				if out == nil {
					out = map[*ir.Var]ir.Expr{}
				}
				out[v] = arg.Value
				break
			}
		}
	}
	return out
}

func substituteVars(pkg *ir.Package, stmts []ir.Stmt, vals map[*ir.Var]ir.Expr) []ir.Stmt {
	if len(vals) == 0 {
		return stmts
	}
	w := newExprWalker(func(e ir.Expr) ir.Expr {
		if id, ok := e.(*ir.Ident); ok {
			if v, ok := id.Sym.In(pkg).(*ir.Var); ok {
				if val, ok := vals[v]; ok {
					return deepCloneExpr(val)
				}
			}
		}
		return e
	})
	return w.stmts(stmts)
}

func substituteVarsExpr(pkg *ir.Package, e ir.Expr, vals map[*ir.Var]ir.Expr) ir.Expr {
	if e == nil || len(vals) == 0 {
		return e
	}
	tmp := substituteVars(pkg, []ir.Stmt{&ir.LocalVar{Init: e}}, vals)
	return tmp[0].(*ir.LocalVar).Init
}

// substitutable reports whether val, handed a component for its context var
// v, may be read in place of v wherever the body reads it: one calling
// nothing but pure functions, and one calling functions that only read,
// unless it is the context's own default. That default -- `#locale`'s
// `defaultLocale()`, which window roots are seeded with -- asked the
// environment once per translated string when substituted, so it is the
// var's to hold; but a provider computing its value from state through a
// function that reads the environment, the Pokédex's
// `i18n.locale(offered(language))`, held as a var was copied once, and html's
// pages never changed language.
func substitutable(pkg *ir.Package, v *ir.Var, val ir.Expr) bool {
	if rereadable(pkg, val) {
		return true
	}
	return ir.Reevaluable(val) && !sameCall(pkg, val, v.Init)
}

// sameCall reports whether a and b are calls of one function with no
// arguments.
func sameCall(pkg *ir.Package, a, b ir.Expr) bool {
	ca, ok := a.(*ir.Call)
	cb, ok2 := b.(*ir.Call)
	return ok && ok2 && ca.Func.In(pkg) != nil && ca.Func.In(pkg) == cb.Func.In(pkg) && len(ca.Args) == 0 && len(cb.Args) == 0
}

// rereadable reports whether e calls nothing but pure functions, so reading
// it twice is reading one value twice.
func rereadable(pkg *ir.Package, e ir.Expr) bool {
	ok := true
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		if c, isCall := x.(*ir.Call); isCall && (c.Func.In(pkg) == nil || c.Func.In(pkg).Purity != ir.PurityPure) {
			ok = false
			return ir.SkipAll
		}
		return nil
	})
	return ok
}

// sortedContexts is ctxs by name, stably.
func sortedContexts(ctxs []*ir.Context) []*ir.Context {
	slices.SortStableFunc(ctxs, func(a, b *ir.Context) int { return strings.Compare(a.Name, b.Name) })
	return ctxs
}
