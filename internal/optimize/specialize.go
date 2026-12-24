package optimize

import (
	"fmt"
	"maps"
	"slices"

	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// maxInlineDepth caps how deep component-call inlining may recurse.
//
// For a recursive component it is not a fallback but a *refusal*: reaching it
// means the recursion did not fold to its base case, and stopping there has
// already made one copy of the body per level -- 2^8 of them for a body with
// two self-calls. So the whole expansion is discarded and the call left to the
// runtime. See inlineCapped.
//
// A recursion that does fold still unrolls, which is the point: `countdown(n=3)`
// on a target with no host language has no runtime to instantiate a component,
// and what should be left is markup.
const maxInlineDepth = 8

// findComponentPkg searches root and its transitive imports for the package
// that declares comp. Returns nil if not found. Used so cross-package
// inlining resolves native imports against the body's owning package.
func findComponentPkg(root *ir.Package, comp *ir.Component) *ir.Package {
	if root == nil {
		return nil
	}
	visited := map[*ir.Package]bool{}
	var walk func(p *ir.Package) *ir.Package
	walk = func(p *ir.Package) *ir.Package {
		if p == nil || visited[p] {
			return nil
		}
		visited[p] = true
		if slices.Contains(p.Components, comp) {
			return p
		}
		for _, imp := range p.Imports {
			if got := walk(imp.Pkg); got != nil {
				return got
			}
		}
		return nil
	}
	return walk(root)
}

// abandoned reports whether what ctx folds is part of a recursion already
// known not to reach its base case, which its outermost call throws away. The
// first path to maxInlineDepth says so; folding the other 2^depth-1 copies of
// the body first was three fifths of compiling a program with one tree view.
func (ctx *evalCtx) abandoned() bool {
	return ctx.unrolling && ctx.inlineCapped != nil && *ctx.inlineCapped
}

// inlineComponentCall attempts to replace a user-component NodeInst with a
// cloned-and-folded copy of the component's body, with the call's prop
// values bound into the body's parameter symbols. Returns nil when the call
// is not a worthwhile inlining target — caller should leave the NodeInst as
// a regular runtime component instantiation.
//
// The motivating case: a `for var x = entries` inside the component body, where
// `entries` is a Prop receiving a compile-time const at the call site. After
// inlining, foldStmts on the cloned body unrolls the loop using the bound
// prop value, and the call site dissolves into ordinary platform NodeInsts.
func inlineComponentCall(n *ir.NodeInst, ctx *evalCtx) []ir.Stmt {
	comp := n.Component.In(ctx.pkg)
	if comp == nil {
		return nil
	}
	// A primitive renders from its declaration, and a builtin node is the
	// compiler's construct until the lowering decides what it is on this
	// target -- a nav.link's body is chosen per node there. Neither has a body
	// for the optimizer to splice.
	if isPrimitiveDecl(comp) {
		return nil
	}
	if ctx.inlining[comp] >= maxInlineDepth {
		if ctx.inlineCapped != nil {
			*ctx.inlineCapped = true
		}
		return nil
	}
	// Stateful components (Vars/Funcs/Timers) carry per-instance state that
	// must be hoisted into the surrounding scope's state container. The
	// optimizer's body-substitution path doesn't clone state — it only
	// splices body statements. Leave stateful components to the lowering
	// pass `passNoInlineComponents`, which properly clones Vars/Funcs into
	// main with per-call-site rename suffixes.
	if len(comp.Vars) > 0 || len(comp.Funcs) > 0 {
		return nil
	}
	// So is a two-way prop the call site leaves unbound (ir.UnboundProps),
	// a cell passImplicitState gives the instance. Spliced here, gtk4's
	// `ui.tabs` read its `selected` as the default it folded to and wrote it
	// in a tab's handler, naming nothing.
	if len(ir.UnboundProps(comp, n)) > 0 {
		return nil
	}
	// A body calling a method of one of its own nodes keeps its boundary.
	// Spliced, the node and the call land in whatever block holds the call
	// site, and a target that builds that block at run time -- a tab on gtk4,
	// a reactive `if` -- reaches no node's method there; as an instance the
	// component splices the node into its own body, where the call reaches
	// it. passNoInlineComponents still splices it wherever it can.
	if callsNodeMethod(ctx.pkg, comp.Stmts) {
		return nil
	}
	// A program's body whose handler reads a prop bound to state keeps its
	// boundary too: spliced, the handler reads the state when the event fires
	// rather than the value the instance was drawn with (ir.ReadsLiveLater).
	// A library body is the lowering's to splice whatever it reads.
	if comp.PkgPath() == "" && ir.ReadsLiveLater(comp, n) {
		return nil
	}
	// An instance something reads through is left to passNoInlineComponents,
	// which records what its splice made of the instance's members.
	if n.Handle != nil && comp.PkgPath() == "" && ctx.reachedThrough()[n.Handle] {
		return nil
	}
	// A node a test reads a prop of is answered from the call as written
	// (passNodePropReads): spliced here, a badge became the span its target
	// draws it with, whose props name no `value`, and the read folded to "".
	if n.ID != "" && ctx.propReadIDs()[n.ID] {
		return nil
	}

	propNames := make(map[string]bool, len(comp.Props))
	for p := range comp.ValueProps() {
		propNames[p.Name] = true
	}

	// Pre-check: only inline when binding the prop into the body would
	// unlock further compile-time folding — either a `for var x = param`
	// unroll, or a pure native call whose argument is a param. Otherwise
	// leave the call as-is so component sharing is preserved.
	//
	// A member that is no value of its family (ir.IsFamilyValue) is spliced
	// whatever its props: it composes members rather than being one, and what
	// it renders is decided here -- an `if` over what its call site handed it
	// folds against the member it is about, which nothing after the splice can
	// do.
	composes := comp.Family.In(ctx.pkg) != nil && !ir.IsFamilyValue(comp)
	if !composes && !bodyHasFoldableParamUse(ctx.pkg, comp.Stmts, propNames) {
		return nil
	}

	// Fold and evaluate each provided prop. Bind whatever is fold-evaluable
	// into the child context — non-const props remain runtime parameters
	// and don't unlock any inlining benefit, but they don't block it either.
	propValues := make(map[string]any, len(n.Props))
	// A prop naming a shared const is substituted as that reference rather
	// than bound as its value, so the body's own reads of it stay references.
	propRefs := map[string]ir.Expr{}
	for p := range n.ValueProps() {
		v := foldPropArg(n, p.Name, p.Read(), ctx)
		if val, ok := evalExpr(v, ctx); ok {
			propValues[p.Name] = val
			if ctx.keepsReference(v, val) {
				propRefs[p.Name] = v
			}
		}
	}
	// If no provided prop folded to a const, the body's for-loop won't
	// unroll either — bail.
	if len(propValues) == 0 && !composes {
		return nil
	}

	paramSyms := findParamSyms(ctx.pkg, comp.Stmts, propNames)
	if len(paramSyms) == 0 && !composes {
		return nil
	}

	// At the types the call site bound: a generic body's `struct { v T }`
	// left as written reached a backend that erases T.
	cloned := cloneStmts(ir.InstantiateStmts(comp.Stmts, ir.ComponentBindings(n)))

	// When inlining a cross-package component, native-call resolution
	// inside the body (e.g. `docs.Highlight(...)`) needs to consult the
	// imports of the component's owning package, not the caller's. Find
	// the owning pkg via a depth-first walk; fall back to the caller's
	// when the component is local.
	bodyPkg := findComponentPkg(ctx.pkg, comp)
	if bodyPkg == nil {
		bodyPkg = ctx.pkg
	}

	childCtx := ctx.childInPkg(bodyPkg)
	childCtx.inlining[comp] = ctx.inlining[comp] + 1
	// A library body was written where the program cannot see it, so a
	// diagnostic about what it became belongs at the node the program wrote.
	if comp.PkgPath() != "" && !childCtx.site.IsValid() {
		childCtx.site = ir.NodePos(n)
	}
	for name, val := range propValues {
		if _, ref := propRefs[name]; ref {
			continue
		}
		if sym, ok := paramSyms[name]; ok {
			childCtx.values[sym] = val
		}
	}

	// A prop the call site left out is bound to the default the declaration
	// wrote. Only the written ones decide whether inlining unlocks a fold, and
	// that decision is above; every prop still has to be *bound*, or its
	// parameter reference is left standing in the spliced body. The lowering's
	// two inliners both fall back this way and this one did not, so
	// `markup.listItem(marker="1.")` kept a bare `task` and the
	// `if task == Task.none` choosing between a bullet and a checkbox was not
	// const: html emitted both branches, and every numbered list item came out
	// with a stray disabled checkbox beside its ordinal.
	//
	// Only where a prop was written, since a call that wrote none is not
	// inlined here at all -- which is why this went unseen.
	defaultSubs := make(map[*ir.Param]ir.Expr)
	written := make(map[string]bool, len(n.Props))
	for p := range n.ValueProps() {
		written[p.Name] = true
	}
	for p := range comp.ValueProps() {
		if written[p.Name] {
			continue
		}
		sym, ok := paramSyms[p.Name]
		if !ok {
			continue
		}
		// A struct's zero is its fields' own defaults, so a body reading
		// `style.fontSize` off an omitted prop gets what the declaration says.
		def := p.Default
		if def == nil {
			def = ir.ZeroExpr(p.Holds())
		}
		if def == nil {
			continue
		}
		if val, ok := evalExpr(foldExpr(def, childCtx), childCtx); ok {
			childCtx.values[sym] = val
			continue
		}
		defaultSubs[sym] = def
	}

	site, ok := siteInCallerScope(n, paramSyms, ctx)
	if !ok {
		return nil
	}
	// Events before slots, as in the lowering's inliners: an emit in spliced
	// slot content is the caller's own, and would otherwise be matched
	// against the handlers this call site gave the callee. Left standing, an
	// emit became one of the caller's events -- `emit("change", k)` in a
	// root component that declares none, against nothing the Go targets
	// define -- and a handler the call site did write was never run.
	press := lower.NamePresses(ctx.pkg, cloned, n)
	cloned = lower.SubstituteEvents(bodyPkg, cloned, n)
	cloned = substituteSlots(bodyPkg, cloned, site)
	// Component-body platform override at inline time: optimize splices the
	// (cloned) body into the parent tree here, before lower's
	// passPlatformExtensionBody runs, so the override must be resolved now while
	// the component boundary is still intact. That pass handles every other path
	// (lower-inlined and non-inlined component bodies); both apply the same
	// override rule.

	// Bind non-const props by substituting their parameter references with the
	// call-site argument expressions. Const props are bound via childCtx.values
	// during foldStmts; non-const props (e.g. a reactive `value=posts`) have no
	// const value to fold, so without this their param refs dangle in the
	// inlined body — the prop renders empty and never reacts. Substitution runs
	// before foldStmts so a substituted expr that turns out constant still folds.
	subs := make(map[*ir.Param]ir.Expr)
	for p := range n.ValueProps() {
		value := p.Read()
		if ref, ok := propRefs[p.Name]; ok {
			value = ref
		} else if _, isConst := propValues[p.Name]; isConst {
			continue
		}
		if param, ok := paramSyms[p.Name]; ok {
			subs[param] = value
		}
	}
	maps.Copy(subs, defaultSubs)
	if len(subs) > 0 {
		substituteParamsInStmts(bodyPkg, cloned, subs)
	}

	// The outermost call of a recursive component watches whether its own
	// expansion bottomed out on maxInlineDepth. Saved and cleared first, so
	// what is observed is this expansion rather than one a sibling made.
	outermost := ctx.inlining[comp] == 0 && ir.ComponentSelfRefs(comp)
	var sawCapped bool
	if outermost && ctx.inlineCapped != nil {
		sawCapped, *ctx.inlineCapped = *ctx.inlineCapped, false
		childCtx.unrolling = true
	}

	folded := foldStmts(cloned, childCtx)

	if outermost && ctx.inlineCapped != nil {
		capped := *ctx.inlineCapped
		*ctx.inlineCapped = sawCapped
		if capped {
			// The recursion never reached its base case, so what was just
			// built is 2^depth copies of the body with a runtime call at every
			// leaf. Leave the call alone and let the target instantiate it.
			return nil
		}
	}

	ctx.fileAssets = childCtx.fileAssets
	if ctx.err == nil {
		ctx.err = childCtx.err
	}
	// The call site's `#id` goes onto the node the body renders, as it does in
	// lower's own inliner. Transferring nothing left a read of that id naming a
	// binding no longer attached to anything: on a Go target
	// `fmt.Sprint(m.dot.R)` against a Model that declares no `dot`, and on html
	// an element the page never fills.
	if n.ID != "" {
		// A test's null test of the id asks after the instance, which a node
		// an `if` or a `for` in its body decides is not: the lowering keeps
		// that one.
		if n.Handle != nil && comp.PkgPath() == "" && ctx.nullTestedIDs()[n.ID] && !ir.NodeIDRendersWithBody(folded) {
			return nil
		}
		ir.AttachNodeID(folded, n.ID, n.Handle)
	}
	ir.AttachNodeSite(folded, n)
	press()
	return folded
}

// substituteParamsInStmts replaces parameter references in a (cloned)
// component body with their call-site argument expressions, wherever an
// expression sits: a node's props and handlers, a boundary's fallback and its
// handler, a slot insertion's arguments and populations, a lambda's body.
// ir.RewriteExprs is the walk that reaches all of them; this one's own switch
// skipped a fallback, and a prop read there was left naming a parameter of a
// component that no longer existed. Mutates in place; operates on cloned IR.
func substituteParamsInStmts(pkg *ir.Package, stmts []ir.Stmt, subs map[*ir.Param]ir.Expr) {
	_ = ir.RewriteExprs(stmts, func(e ir.Expr) (ir.Expr, error) {
		if id, ok := e.(*ir.Ident); ok {
			if p, ok := id.Sym.In(pkg).(*ir.Param); ok {
				if arg, found := subs[p]; found {
					return cloneExpr(arg), ir.SkipDir
				}
			}
		}
		return e, nil
	})
}

// bodyHasFoldableParamUse reports whether stmts contain a use of one of the
// named params that could fold to a constant if the param is bound. Patterns
// that count:
//
//  1. a for-loop whose Iter is the param ident (unrolls to static stmts);
//  2. an if-cond that mentions the param (folds to a static branch);
//  3. a call argument that is or contains the param ident (the call may
//     then evaluate at compile time, e.g. a pure Go helper);
//  4. a binary/select/index/conversion where the param appears (operand
//     becomes a literal once bound).
//
// Anything covered above turns into structurally different output once the
// param is bound; everything else keeps the unspecialized component shared.
func bodyHasFoldableParamUse(pkg *ir.Package, stmts []ir.Stmt, propNames map[string]bool) bool {
	found := false
	var visitStmts func(stmts []ir.Stmt)
	var visitExpr func(e ir.Expr)
	isParamIdent := func(e ir.Expr) bool {
		id, ok := e.(*ir.Ident)
		if !ok || id.Sym.In(pkg) == nil {
			return false
		}
		p, ok := id.Sym.In(pkg).(*ir.Param)
		return ok && propNames[p.Name]
	}
	visitExpr = func(e ir.Expr) {
		if found || e == nil {
			return
		}
		switch x := e.(type) {
		case *ir.Call:
			for _, a := range x.Args {
				if isParamIdent(a.Value) {
					found = true
					return
				}
				visitExpr(a.Value)
			}
			visitExpr(x.Receiver)
		case *ir.Binary:
			if isParamIdent(x.Left) || isParamIdent(x.Right) {
				found = true
				return
			}
			visitExpr(x.Left)
			visitExpr(x.Right)
		case *ir.Unary:
			if isParamIdent(x.Operand) {
				found = true
				return
			}
			visitExpr(x.Operand)
		case *ir.Ternary:
			if isParamIdent(x.Cond) {
				found = true
				return
			}
			visitExpr(x.Cond)
			visitExpr(x.Then)
			visitExpr(x.Else)
		case *ir.MatchExpr:
			if isParamIdent(x.Subject) {
				found = true
				return
			}
			visitExpr(x.Subject)
			for _, arm := range x.Arms {
				visitExpr(arm.Value)
			}
		case *ir.Conversion:
			if isParamIdent(x.Operand) {
				found = true
				return
			}
			visitExpr(x.Operand)
		case *ir.Select:
			if isParamIdent(x.Operand) {
				found = true
				return
			}
			visitExpr(x.Operand)
		case *ir.Index:
			if isParamIdent(x.Operand) || isParamIdent(x.Idx) {
				found = true
				return
			}
			visitExpr(x.Operand)
			visitExpr(x.Idx)
		case *ir.ListLit:
			for _, el := range x.Elems {
				visitExpr(el)
			}
		case *ir.StructLit:
			for _, f := range x.Fields {
				visitExpr(f.Value)
			}
		case *ir.MapLitIR:
			for _, kv := range x.Entries {
				visitExpr(kv.Key)
				visitExpr(kv.Value)
			}
		case *ir.Spread:
			visitExpr(x.Operand)
		case *ir.CConvert:
			visitExpr(x.Operand)
		case *ir.Literal, *ir.Ident, *ir.ContextRead, *ir.SlotEmpty, *ir.Lambda, *ir.Closure:
			// Literals/Idents have no param-call shape; lambda bodies
			// are opaque to this scan (they have their own scope).
		default:
			panic(fmt.Sprintf("bodyHasFoldableParamUse.visitExpr: unhandled expr %T", x))
		}
	}
	visitStmts = func(stmts []ir.Stmt) {
		for _, s := range stmts {
			if found {
				return
			}
			switch n := s.(type) {
			case *ir.For:
				if isParamIdent(n.Iter) {
					found = true
					return
				}
				visitExpr(n.Iter)
				visitStmts(n.Body)
				visitStmts(n.Else)
			case *ir.NodeInst:
				for p := range n.ValueProps() {
					visitExpr(p.Read())
					if found {
						return
					}
				}
				visitStmts(n.Children)
			case *ir.If:
				if isParamIdent(n.Cond) {
					found = true
					return
				}
				visitExpr(n.Cond)
				visitStmts(n.Body)
				visitStmts(n.Else)
			case *ir.Match:
				if isParamIdent(n.Subject) {
					found = true
					return
				}
				visitExpr(n.Subject)
				for _, arm := range n.Arms {
					visitStmts(arm.Body)
				}
			case *ir.SlotInst:
				visitStmts(n.Children)
			case *ir.Assign:
				visitExpr(n.Value)
			case *ir.LocalVar:
				visitExpr(n.Init)
			case *ir.Return:
				visitExpr(n.Value)
			case *ir.CallStmt:
				if n.Call != nil {
					visitExpr(n.Call)
				}
			case *ir.ContextProvider:
				if isParamIdent(n.Value) {
					found = true
					return
				}
				visitExpr(n.Value)
				visitStmts(n.Children)
			case *ir.ErrorBoundary:
				visitStmts(n.Children)
			case *ir.Toggle:
				if isParamIdent(n.Target) {
					found = true
					return
				}
				visitExpr(n.Target)
			case *ir.CanvasRedrawStmt, *ir.Break, *ir.Continue:
				// No param exprs.
			default:
				panic(fmt.Sprintf("bodyHasFoldableParamUse.visitStmts: unhandled stmt %T", n))
			}
		}
	}
	visitStmts(stmts)
	return found
}

// findParamSyms walks stmts and collects one representative *ir.Param symbol
// per name that appears as an Ident.Sym. Mirrors findLoopVar.
func findParamSyms(pkg *ir.Package, stmts []ir.Stmt, propNames map[string]bool) map[string]*ir.Param {
	out := make(map[string]*ir.Param)
	// Every expression the body holds, a fallback's and a handler's included:
	// a param found nowhere is a param left unsubstituted, naming a component
	// the splice has removed.
	_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok {
			if p, ok := id.Sym.In(pkg).(*ir.Param); ok && !p.Event && propNames[p.Name] {
				if _, dup := out[p.Name]; !dup {
					out[p.Name] = p
				}
			}
		}
		return nil
	})
	return out
}

// slotBindings pairs a population's declared params with the values the
// insertion passed, by position.
func slotBindings(sc *ir.SlotContent, si *ir.SlotInst) map[*ir.Param]ir.Expr {
	subs := make(map[*ir.Param]ir.Expr, len(sc.Params))
	for i, prm := range sc.Params {
		if i < len(si.Args) {
			subs[prm] = si.Args[i]
		}
	}
	return subs
}

// siteInCallerScope is the call site with the content it supplies resolved
// against the caller's bindings, where that content reads a parameter the
// callee is about to rebind.
//
// Content written at a call site reads the caller's scope, and the splice puts
// it in the callee's, where a parameter is bound by pointer. The two are one
// scope only when the content names a parameter of the callee itself, which is
// a recursion: `frame(n=n - 1) { text(value="level {n}") }` written in
// frame's own body means the enclosing frame's n, and bound with the callee's,
// html rendered `level 1, level 0` for `level 2, level 1`. So each such read is
// replaced by the value the caller holds for it first. One the caller holds no
// value for cannot be told apart from the callee's after the splice, and the
// call is left to the target (false).
func siteInCallerScope(n *ir.NodeInst, params map[string]*ir.Param, ctx *evalCtx) (*ir.NodeInst, bool) {
	rebound := make(map[*ir.Param]bool, len(params))
	for _, p := range params {
		rebound[p] = true
	}
	reads := func(stmts []ir.Stmt) bool {
		found := false
		_ = ir.RewriteExprs(stmts, func(e ir.Expr) (ir.Expr, error) {
			if id, ok := e.(*ir.Ident); ok {
				if p, ok := id.Sym.In(ctx.pkg).(*ir.Param); ok && rebound[p] {
					found = true
				}
			}
			return e, nil
		})
		return found
	}
	readsAny := reads(n.Children)
	for _, sc := range n.Slots {
		readsAny = readsAny || reads(sc.Body)
	}
	if !readsAny {
		return n, true
	}

	ok := true
	resolve := func(stmts []ir.Stmt) []ir.Stmt {
		out := cloneStmts(stmts)
		_ = ir.RewriteExprs(out, func(e ir.Expr) (ir.Expr, error) {
			id, isIdent := e.(*ir.Ident)
			if !isIdent {
				return e, nil
			}
			p, isParam := id.Sym.In(ctx.pkg).(*ir.Param)
			if !isParam || !rebound[p] {
				return e, nil
			}
			val, found := ctx.values[p]
			if !found {
				ok = false
				return e, nil
			}
			return irFromValue(ctx.pkg, val, id.Type), ir.SkipDir
		})
		return out
	}
	site := *n
	site.Children = resolve(n.Children)
	if n.Slots != nil {
		site.Slots = make(map[string]*ir.SlotContent, len(n.Slots))
		for name, sc := range n.Slots {
			site.Slots[name] = &ir.SlotContent{Params: sc.Params, Body: resolve(sc.Body)}
		}
	}
	return &site, ok
}

// substituteSlots replaces *ir.SlotInst nodes in stmts with what the call site
// supplied. Operates on cloned IR, so mutation is safe, and the clone keeps the
// populator's *ir.Param, which is what the bindings are keyed by.
func substituteSlots(pkg *ir.Package, stmts []ir.Stmt, callsite *ir.NodeInst) []ir.Stmt {
	sp := ir.SlotSplicer{
		Clone: cloneStmts,
		Bind: func(body []ir.Stmt, sc *ir.SlotContent, si *ir.SlotInst) []ir.Stmt {
			substituteParamsInStmts(pkg, body, slotBindings(sc, si))
			return body
		},
	}
	return sp.Substitute(stmts, callsite)
}

func (ctx *evalCtx) nullTestedIDs() map[string]bool {
	if !ctx.nullTestedSet {
		ctx.nullTestedSet = true
		ctx.nullTested = ir.NullTestedIDs(ctx.pkg)
	}
	return ctx.nullTested
}

func (ctx *evalCtx) propReadIDs() map[string]bool {
	if !ctx.propReadSet {
		ctx.propReadSet = true
		ctx.propRead = ir.PropReadIDs(ctx.pkg)
	}
	return ctx.propRead
}

func (ctx *evalCtx) reachedThrough() map[*ir.Var]bool {
	if !ctx.reachedIDsSet {
		ctx.reachedIDsSet = true
		ctx.reachedIDs = ir.ReachedHandles(ctx.pkg)
	}
	return ctx.reachedIDs
}

// callsNodeMethod reports whether stmts call a method through a node's
// handle: `ask.refresh()`, written as a call taking the handle as its
// receiver or its first argument.
func callsNodeMethod(pkg *ir.Package, stmts []ir.Stmt) bool {
	found := false
	_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
		call, ok := e.(*ir.Call)
		if !ok || call.Func.In(pkg) == nil || found {
			return nil
		}
		recv := call.Receiver
		if recv == nil && len(call.Args) > 0 && len(call.Func.In(pkg).Params) > 0 && call.Func.In(pkg).Params[0].Receiver {
			recv = call.Args[0].Value
		}
		if id, ok := recv.(*ir.Ident); ok {
			if v, ok := id.Sym.In(pkg).(*ir.Var); ok && v.NodeHandle {
				found = true
			}
		}
		return nil
	})
	return found
}
