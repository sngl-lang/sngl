package codegen

import (
	"fmt"

	"duckfam.us/sngl/ir"
)

// DepTracker tracks reactive dependencies between vars and computed funcs.
// All set fields are keyed on *ir.Var pointers, not names, so that same-named
// vars in different scopes don't collide.
type DepTracker struct {
	ModelVars     map[ir.Symbol]struct{}
	ComputedFuncs map[*ir.Func]struct{}
	ComputedDeps  map[*ir.Func]map[ir.Symbol]struct{}

	// Components resolves `this.<field>` when the owning component is known.
	Components []*ir.Component

	// pkg is the build's package the tracker was derived from, under which
	// the references in what it walks are read.
	pkg *ir.Package
}

// NewDepTracker retains the caller's maps rather than copying them.
func NewDepTracker(modelVars map[ir.Symbol]struct{}, computedFuncs map[*ir.Func]struct{}, computedDeps map[*ir.Func]map[ir.Symbol]struct{}) *DepTracker {
	return &DepTracker{
		ModelVars:     modelVars,
		ComputedFuncs: computedFuncs,
		ComputedDeps:  computedDeps,
	}
}

// NewDepTrackerFromPkg derives a DepTracker from an ir.Package. Computed funcs
// are the zero-param pure funcs, their deps taken from Func.Reads.
func NewDepTrackerFromPkg(pkg *ir.Package) *DepTracker {
	model := make(map[ir.Symbol]struct{})
	computed := make(map[*ir.Func]struct{})
	computedDeps := make(map[*ir.Func]map[ir.Symbol]struct{})

	if pkg == nil {
		return &DepTracker{ModelVars: model, ComputedFuncs: computed, ComputedDeps: computedDeps}
	}

	// Every owner contributes. These sets are keyed by *ir.Var and *ir.Func
	// rather than by name, so two components declaring `count` are two
	// entries and there is nothing to disambiguate -- unlike the name-keyed
	// sets in AnalyzeCommon, which can take only the root component's.
	for _, o := range ir.Owners(pkg) {
		for _, v := range o.Vars {
			model[v] = struct{}{}
		}
		for _, f := range o.Funcs {
			if !IsComputed(f) {
				continue
			}
			computed[f] = struct{}{}
			deps := make(map[ir.Symbol]struct{})
			for _, r := range f.Reads {
				deps[r] = struct{}{}
			}
			computedDeps[f] = deps
		}
	}
	// A page's params cell is not a declaration any owner made -- the page's
	// population binds it and the request fills it in -- so Owners has nothing
	// to yield. It is tracked for the same reason state is: an expression
	// reading one has a dependency, and an updater with no dependencies is
	// pruned, which left a bound href with nothing to write it and an element
	// whose id was then stripped as unreferenced. The node a target renders a
	// nav.page as carries it, and so does the surface a document is written
	// from (html's documentsOf moves it there).
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if inst, ok := n.(*ir.NodeInst); ok && inst.Params != nil {
			model[inst.Params] = struct{}{}
		}
		return nil
	})
	return &DepTracker{
		ModelVars:     model,
		ComputedFuncs: computed,
		ComputedDeps:  computedDeps,
		Components:    pkg.Components,
		pkg:           pkg,
	}
}

// ExprDeps returns the set of model vars that a tracked expression reads,
// expanded transitively through computed funcs. currentComp resolves implicit
// `this` and may be nil outside a component.
func (dt *DepTracker) ExprDeps(currentComp *ir.Component, expr ir.Expr) map[ir.Symbol]struct{} {
	if expr == nil {
		return nil
	}
	w := newExtractor(dt, currentComp, true)
	w.walkExpr(expr)
	return dt.ExpandDeps(w.deps)
}

// ExpandDeps copies the input set and unions in the dependencies of every
// computed func whose own deps overlap. It does not iterate to a fixed point.
func (dt *DepTracker) ExpandDeps(deps map[ir.Symbol]struct{}) map[ir.Symbol]struct{} {
	result := make(map[ir.Symbol]struct{}, len(deps))
	for v := range deps {
		result[v] = struct{}{}
	}
	for fn, fnDeps := range dt.ComputedDeps {
		if _, isComputed := dt.ComputedFuncs[fn]; !isComputed {
			continue
		}
		for d := range fnDeps {
			if _, ok := deps[d]; ok {
				for x := range fnDeps {
					result[x] = struct{}{}
				}
				break
			}
		}
	}
	return result
}

// MutatedFields includes writes that reach a var through called helpers.
func MutatedFields(currentComp *ir.Component, dt *DepTracker, s ir.Stmt) map[ir.Symbol]struct{} {
	if s == nil || dt == nil {
		return nil
	}
	w := newExtractor(dt, currentComp, false)
	w.walkStmt(s)
	return w.mutated
}

// depExtractor is the substituting dep walker: one instance per top-level
// entry into ExprDeps/MutatedFields, recursing into Call bodies with cloned
// frames that share deps/mutated/visited.
type depExtractor struct {
	tracker      *DepTracker
	pkg          *ir.Package
	bindings     map[string]ir.Expr
	visited      map[*ir.Func]struct{}
	deps         map[ir.Symbol]struct{}
	mutated      map[ir.Symbol]struct{}
	implicitThis *ir.Component
	tracking     bool

	// paramTypes decides whether a write through a param propagates:
	// component/ref/list/map do, value types do not.
	paramTypes map[string]*ir.Type
}

func newExtractor(dt *DepTracker, currentComp *ir.Component, tracking bool) *depExtractor {
	var pkg *ir.Package
	if dt != nil {
		pkg = dt.pkg
	}
	return &depExtractor{
		tracker:      dt,
		pkg:          pkg,
		visited:      make(map[*ir.Func]struct{}),
		deps:         make(map[ir.Symbol]struct{}),
		mutated:      make(map[ir.Symbol]struct{}),
		implicitThis: currentComp,
		tracking:     tracking,
	}
}

// cloneFrame shares deps/mutated/visited with the caller; bindings and
// paramTypes are reset for the caller to fill from the callee's params.
func (w *depExtractor) cloneFrame() *depExtractor {
	return &depExtractor{
		tracker:      w.tracker,
		pkg:          w.pkg,
		visited:      w.visited,
		deps:         w.deps,
		mutated:      w.mutated,
		implicitThis: w.implicitThis,
		tracking:     w.tracking,
	}
}

// peelRoot returns the leftmost Ident and the field adjacent to it: for
// `this.p.x`, (Ident{this}, "p"). Deeper accesses are subsumed by the
// whole-var dep on the root var.
func peelRoot(e ir.Expr) (root *ir.Ident, field string) {
	for {
		switch n := e.(type) {
		case *ir.Ident:
			return n, field
		case *ir.Select:
			field = n.Field
			e = n.Operand
		case *ir.Index:
			e = n.Operand
		default:
			return nil, ""
		}
	}
}

// resolveVar returns the *ir.Var an expression ultimately accesses, or nil.
func (w *depExtractor) resolveVar(e ir.Expr) ir.Symbol {
	return w.resolveVarGuarded(e, nil)
}

// resolveVarGuarded tracks in seen the names whose bindings are currently
// being expanded, so a self-referencing binding falls through to the
// non-binding branches instead of blowing the stack.
func (w *depExtractor) resolveVarGuarded(e ir.Expr, seen map[string]struct{}) ir.Symbol {
	root, field := peelRoot(e)
	if root == nil {
		return nil
	}
	if expr, bound := w.bindings[root.Name]; bound {
		if _, cycling := seen[root.Name]; !cycling {
			next := seen
			if next == nil {
				next = make(map[string]struct{}, 1)
			}
			next[root.Name] = struct{}{}
			if field == "" {
				return w.resolveVarGuarded(expr, next)
			}
			return w.resolveVarGuarded(&ir.Select{Operand: expr, Field: field}, next)
		}
		// Cycle: fall through to non-binding resolution on root itself.
	}
	if root.Name == ir.ReceiverParam && w.implicitThis != nil && field != "" {
		return lookupCompVar(w.implicitThis, field)
	}
	switch sym := root.Sym.In(w.pkg).(type) {
	case *ir.Var:
		return sym
	case *ir.Param:
		return sym
	}
	if comp, ok := root.Sym.In(w.pkg).(*ir.Component); ok && field != "" {
		return lookupCompVar(comp, field)
	}
	return nil
}

func lookupCompVar(c *ir.Component, name string) *ir.Var {
	if c == nil {
		return nil
	}
	for _, v := range c.Vars {
		if v.Name == name {
			return v
		}
	}
	return nil
}

func (w *depExtractor) walkExpr(e ir.Expr) {
	if e == nil {
		return
	}
	switch n := e.(type) {
	case *ir.Literal, *ir.ContextRead:
		// terminals
	case *ir.Ident:
		if w.tracking {
			if v := w.resolveVar(n); v != nil {
				if _, isModel := w.tracker.ModelVars[v]; isModel {
					w.deps[v] = struct{}{}
				}
			}
		}
	case *ir.Select:
		if w.tracking {
			if v := w.resolveVar(n); v != nil {
				if _, isModel := w.tracker.ModelVars[v]; isModel {
					w.deps[v] = struct{}{}
				}
				return
			}
		}
		w.walkExpr(n.Operand)
	case *ir.Index:
		if w.tracking {
			if v := w.resolveVar(n); v != nil {
				if _, isModel := w.tracker.ModelVars[v]; isModel {
					w.deps[v] = struct{}{}
				}
			}
		}
		w.walkExpr(n.Operand)
		w.walkExpr(n.Idx)
	case *ir.Binary:
		w.walkExpr(n.Left)
		w.walkExpr(n.Right)
	case *ir.Unary:
		w.walkExpr(n.Operand)
	case *ir.Ternary:
		w.walkExpr(n.Cond)
		w.walkExpr(n.Then)
		w.walkExpr(n.Else)
	case *ir.MatchExpr:
		w.walkExpr(n.Subject)
		for _, arm := range n.Arms {
			for _, p := range arm.Patterns {
				w.walkExpr(p)
			}
			w.walkExpr(arm.Value)
		}
	case *ir.Conversion:
		w.walkExpr(n.Operand)
	case *ir.CConvert:
		w.walkExpr(n.Operand)
	case *ir.ListLit:
		for _, el := range n.Elems {
			w.walkExpr(el)
		}
	case *ir.StructLit:
		for _, f := range n.Fields {
			w.walkExpr(f.Value)
		}
	case *ir.MapLitIR:
		for _, en := range n.Entries {
			w.walkExpr(en.Key)
			w.walkExpr(en.Value)
		}
	case *ir.Spread:
		w.walkExpr(n.Operand)
	case *ir.Lambda:
		if n.Func != nil {
			for _, s := range n.Func.Block {
				w.walkStmt(s)
			}
		}
	case *ir.Closure:
		if n.Func.In(w.pkg) != nil {
			for _, s := range n.Func.In(w.pkg).Block {
				w.walkStmt(s)
			}
		}
		if n.State != nil {
			w.walkExpr(n.State)
		}
	case *ir.Call:
		w.walkCall(n)
	default:
		// Skipping an unknown kind is not conservative: a missed read
		// under-counts the deps and yields a view that never re-renders.
		panic(fmt.Sprintf("codegen: depExtractor.walkExpr: unhandled ir.Expr %T", e))
	}
}

func (w *depExtractor) walkCall(c *ir.Call) {
	if c.Receiver != nil {
		w.walkExpr(c.Receiver)
	}
	for _, a := range c.Args {
		w.walkExpr(a.Value)
	}
	fn := c.Func.In(w.pkg)
	if fn == nil || opaqueFunc(fn) {
		return
	}
	if _, seen := w.visited[fn]; seen {
		return
	}
	sub := w.cloneFrame()
	sub.bindings = make(map[string]ir.Expr, len(fn.Params))
	sub.paramTypes = make(map[string]*ir.Type, len(fn.Params))
	for i, p := range fn.Params {
		if i < len(c.Args) {
			sub.bindings[p.Name] = c.Args[i].Value
		}
		sub.paramTypes[p.Name] = p.Type
	}
	// A component method's body resolves `this.x` against its own component.
	if fn.IsMethod() {
		for _, comp := range w.tracker.Components {
			if comp.Name == fn.RecvName() {
				sub.implicitThis = comp
				break
			}
		}
	}
	sub.visited[fn] = struct{}{}
	for _, s := range fn.Block {
		sub.walkStmt(s)
	}
}

func (w *depExtractor) walkStmt(s ir.Stmt) {
	if s == nil {
		return
	}
	switch n := s.(type) {
	case *ir.Assign:
		w.recordWrite(n.Target)
		w.walkExpr(n.Value)
	case *ir.Toggle:
		w.recordWrite(n.Target)
	case *ir.Return:
		w.walkExpr(n.Value)
	case *ir.LocalVar:
		w.walkExpr(n.Init)
	case *ir.If:
		w.walkExpr(n.Cond)
		for _, c := range n.Body {
			w.walkStmt(c)
		}
		for _, c := range n.Else {
			w.walkStmt(c)
		}
		// A catch block runs its handler when a raise leaves the body, so
		// what the handler writes is written by the statement the block is.
		// The handler is an alias -- a boundary's or a window's -- that no
		// walk reaches through the tree once the boundary is spliced away.
		if h := n.Catch; h != nil && h.Func != nil {
			for _, c := range h.Func.Block {
				w.walkStmt(c)
			}
		}
	case *ir.Match:
		w.walkExpr(n.Subject)
		for _, arm := range n.Arms {
			for _, c := range arm.Body {
				w.walkStmt(c)
			}
		}
	case *ir.For:
		w.walkExpr(n.Iter)
		for _, c := range n.Body {
			w.walkStmt(c)
		}
		for _, c := range n.Else {
			w.walkStmt(c)
		}
	case *ir.Emit:
		for _, a := range n.Args {
			w.walkExpr(a.Value)
		}
	case *ir.CallStmt:
		if n.Call != nil {
			w.walkExpr(n.Call)
		}
	case *ir.NodeInst:
		for _, p := range n.Props {
			w.walkExpr(p.Value)
		}
		for i := range n.Bindings {
			w.recordWrite(n.Bindings[i].Target)
		}
		for _, c := range n.Children {
			w.walkStmt(c)
		}
	case *ir.SlotInst:
		for _, c := range n.Children {
			w.walkStmt(c)
		}
	case *ir.ErrorBoundary:
		for _, c := range n.Children {
			w.walkStmt(c)
		}
		if n.Handler != nil && n.Handler.Func != nil {
			for _, c := range n.Handler.Func.Block {
				w.walkStmt(c)
			}
		}
	case *ir.CanvasRedrawStmt:
		// Carries NodeInst and Func pointers only; listed rather than
		// defaulted so the arm below catches a genuinely new statement kind.
	case *ir.Break, *ir.Continue:
		// A loop escape reads nothing.
	default:
		// As in walkExpr: a statement not descended into hides every read
		// inside it.
		panic(fmt.Sprintf("codegen: depExtractor.walkStmt: unhandled ir.Stmt %T", s))
	}
}

// recordWrite is gated on SNGL's parameter semantics: a write through a
// value-typed param does not propagate to the caller.
func (w *depExtractor) recordWrite(target ir.Expr) {
	if target == nil {
		return
	}
	root, _ := peelRoot(target)
	if root != nil {
		if _, bound := w.bindings[root.Name]; bound {
			if t := w.paramTypes[root.Name]; t != nil && !propagatesWrite(t) {
				return
			}
		}
	}
	v := w.resolveVar(target)
	if v == nil {
		return
	}
	if _, isModel := w.tracker.ModelVars[v]; isModel {
		w.mutated[v] = struct{}{}
	}
}

// propagatesWrite reports whether writes through a param of this type
// propagate to the caller.
func propagatesWrite(t *ir.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case ir.TypeComponent, ir.TypeInstance, ir.TypeRef, ir.TypeList, ir.TypeMap:
		return true
	}
	return false
}

// opaqueFunc reports whether a function should not be recursed into: stdlib
// intrinsics, native/scheme-imported funcs, and any func lacking an AST source.
func opaqueFunc(fn *ir.Func) bool {
	if fn == nil {
		return true
	}
	if fn.AST == nil {
		return true
	}
	if fn.Intrinsic != "" {
		return true
	}
	if fn.Foreign.Path != "" {
		return true
	}
	return false
}
